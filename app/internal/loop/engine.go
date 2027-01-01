package loop

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"agentlite/internal/project"
)

// ProjectProvider enumerates all projects currently accessible on this computer.
type ProjectProvider func() []ProjectRef

// RunDigestHook receives non-empty Loop run summaries so the host can publish a FeedPost.
type RunDigestHook func(l Loop, run RunRecord, metrics []MetricSpec, newInsights []Insight)

// Service orchestrates local-first cross-project Loop runs, hardware evidence
// verification, lazy A/B solution generation, and staged internal ChangeSets.
type Service struct {
	store      *Store
	projectsFn ProjectProvider
	llmFn      LLMFunc
	digestFn   RunDigestHook
	nowFn      func() time.Time
}

func NewService(store *Store, projectsFn ProjectProvider) *Service {
	return &Service{
		store:      store,
		projectsFn: projectsFn,
		nowFn:      func() time.Time { return time.Now().UTC() },
	}
}

func (svc *Service) Store() *Store                          { return svc.store }
func (svc *Service) SetLLM(fn LLMFunc)                      { svc.llmFn = fn }
func (svc *Service) SetDigestHook(fn RunDigestHook)         { svc.digestFn = fn }
func (svc *Service) SetClock(fn func() time.Time)           { svc.nowFn = fn }

func (svc *Service) AccessibleProjects() []ProjectRef {
	if svc.projectsFn == nil {
		return nil
	}
	return svc.projectsFn()
}

// ListOverviews returns dashboard LoopOverview cards (optionally filtered to a single projectID).
func (svc *Service) ListOverviews(projectID string) ([]LoopOverview, error) {
	loops, err := svc.store.ListLoops()
	if err != nil {
		return nil, err
	}
	var out []LoopOverview
	for _, l := range loops {
		if projectID != "" && !l.CoversProject(projectID) {
			continue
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
	resolved, _ := svc.store.ListInsights(l.ID, InsightResolved)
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
	return LoopOverview{
		Loop:              l,
		Metrics:           metrics,
		SuggestionsCount:  len(active),
		InReviewCount:     inReview,
		ResolvedCount:     len(resolved),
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
		if l.Status != StatusActive || l.SchedulePreset == "manual" {
			continue
		}
		if l.NextRunAt != nil && l.NextRunAt.After(now) {
			continue
		}
		if rec, err := svc.RunLoop(ctx, l.ID, false); err == nil {
			records = append(records, rec)
		}
	}
	return records
}

// RunLoop executes the 6-phase single-writer inspection pipeline for loopID.
func (svc *Service) RunLoop(ctx context.Context, loopID string, manual bool) (RunRecord, error) {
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

	// Phase 0: Read-only snapshot across all covered accessible projects + 0-Token Gate.
	snap := ScanProjects(l, svc.AccessibleProjects(), started)
	specs, _ := svc.store.ListMetricSpecs(l.ID)

	changedSources, err := svc.diffCursors(l.ID, snap)
	if err != nil {
		return RunRecord{}, err
	}
	timeSensitiveDue := hasTimeWindowMetric(specs) && (l.LastRunAt == nil || started.Sub(*l.LastRunAt) >= 6*time.Hour)

	if !manual && l.RunCount > 0 && changedSources == 0 && !timeSensitiveDue {
		rec := RunRecord{
			ID:         runID,
			LoopID:     l.ID,
			Kind:       runKind,
			Status:     "gate_closed",
			GateReason: "无新增或变更的项目文件/表记录，跳过模型调用（消耗 0 Token）",
			TokensUsed: 0,
			Summary:    "0 Token 门禁休眠",
			StartedAt:  started,
			FinishedAt: svc.nowFn(),
		}
		_ = svc.commitGateClosed(l, rec)
		return rec, nil
	}

	// Phase 0.5 & Phase 1: Incremental Fact Register + Deterministic SQLite Metric Evaluation.
	tokensUsed, err := svc.store.RefreshFactRegister(ctx, l, snap, svc.llmFn)
	if err != nil {
		return RunRecord{}, err
	}
	metricResults, err := svc.store.EvaluateMetrics(l, specs, snap, runID)
	if err != nil {
		return RunRecord{}, err
	}

	// Phase 2: Lead Discovery -> Hardware Go Evidence Verification -> Anti-Nag & Rubric Filtering.
	dismissedKeys := svc.loadDismissedKeys(l.ID)
	existingActive, _ := svc.store.ListInsights(l.ID, InsightActive)
	facts, _ := svc.store.listScopedFacts(l)

	rawCandidates := discoverGroundedInsights(l, snap, facts, started)
	var verifiedCandidates []Insight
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
		verifiedCandidates = append(verifiedCandidates, cand)
	}

	sortInsightsByPriority(verifiedCandidates)
	maxNew := MaxIncrementalInsights
	if runKind == "baseline" {
		maxNew = MaxBaselineInsights
	}

	// Separate updates to still-active insights from brand-new discoveries, and resolve fixed ones!
	stillPresent := map[string]Insight{}
	var brandNew []Insight
	existingMap := map[string]Insight{}
	for _, ex := range existingActive {
		existingMap[ex.DedupeKey] = ex
	}
	for _, cand := range verifiedCandidates {
		if _, exists := existingMap[cand.DedupeKey]; exists {
			stillPresent[cand.DedupeKey] = cand
		} else if len(brandNew) < maxNew {
			brandNew = append(brandNew, cand)
		}
	}

	// Combine active list for ranking & Phase 4 lazy/upfront A/B Solution generation.
	var finalActive []Insight
	for _, ex := range existingActive {
		if upd, ok := stillPresent[ex.DedupeKey]; ok {
			upd.ID = ex.ID
			upd.Liked = ex.Liked
			upd.CreatedAt = ex.CreatedAt
			upd.Solutions = ex.Solutions
			finalActive = append(finalActive, upd)
		}
	}
	finalActive = append(finalActive, brandNew...)
	sortInsightsByPriority(finalActive)
	for i := range finalActive {
		finalActive[i].Rank = i + 1
		// Phase 4: Upfront A/B Solutions ONLY for top UpfrontSolutionRanks (2); ranks 3..8 build lazily on open!
		if i < UpfrontSolutionRanks && len(finalActive[i].Solutions) == 0 {
			finalActive[i].Solutions = buildContrastingSolutions(finalActive[i], snap)
		}
	}

	// Phase 3: Compute Loop Health & concise diagnosis tooltip.
	health, healthReason := synthesizeLoopHealth(l, finalActive, metricResults, snap)

	// Phase 5: Single-Writer Atomic SQLite Commit (advancing cursors in the exact same transaction!).
	finished := svc.nowFn()
	rec := RunRecord{
		ID:          runID,
		LoopID:      l.ID,
		Kind:        runKind,
		Status:      "completed",
		TokensUsed:  tokensUsed,
		NewInsights: len(brandNew),
		Summary:     fmt.Sprintf("扫描 %d 个项目 / %d 份文件，发现 %d 项新建议（当前待处理 %d 项）", len(snap.Projects), len(snap.Files), len(brandNew), len(finalActive)),
		StartedAt:   started,
		FinishedAt:  finished,
	}

	if err := svc.commitFullRun(l, snap, rec, metricResults, existingActive, stillPresent, finalActive, health, healthReason, filteredByRubric); err != nil {
		return RunRecord{}, err
	}

	if svc.digestFn != nil && (len(brandNew) > 0 || hasMetricRegression(specs, metricResults)) {
		updatedLoop, _ := svc.store.GetLoop(l.ID)
		updatedMetrics, _ := svc.store.ListMetricSpecs(l.ID)
		svc.digestFn(updatedLoop, rec, updatedMetrics, brandNew)
	}
	return rec, nil
}

// EnsureSolutions builds A/B Solutions lazily on open for Insights ranked > UpfrontSolutionRanks.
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
	if err := svc.store.SaveSolutions(ins.ID, sols); err != nil {
		return Insight{}, err
	}
	return svc.store.GetInsight(ins.ID)
}

// StartSolution drafts a staged internal ChangeSet ("Business PR") with real
// 3-way Merge3Text diff previews and a copyable action brief — never mutating
// project files or external systems automatically.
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
		csID = prev.ID
		rev = prev.Rev + 1
	}

	var items []ChangeItem
	if sol.TargetProjectID != "" && sol.TargetPath != "" && sol.DraftContent != "" {
		baseContent := ""
		baseHash := ""
		projTitle := sol.TargetProjectID
		for _, p := range snap.Projects {
			if p.ID == sol.TargetProjectID {
				projTitle = p.Title
				break
			}
		}
		for _, f := range snap.Files {
			if f.ProjectID == sol.TargetProjectID && f.RelPath == sol.TargetPath {
				baseContent = f.Content
				baseHash = f.ContentHash
				break
			}
		}
		diffText := BuildUnifiedDiffPreview(sol.TargetPath, baseContent, sol.DraftContent)
		kind := DeliverProposalDiff
		if strings.HasSuffix(sol.TargetPath, "doc.json") || strings.HasSuffix(sol.TargetPath, "sheet.json") || strings.HasSuffix(sol.TargetPath, "deck.json") {
			kind = DeliverStudioPatch
		}
		items = append(items, ChangeItem{
			Kind:            kind,
			Title:           fmt.Sprintf("修订 %s / %s", projTitle, sol.TargetPath),
			ProjectID:       sol.TargetProjectID,
			ProjectTitle:    projTitle,
			TargetPath:      sol.TargetPath,
			BaseHash:        baseHash,
			BaseContent:     baseContent,
			ProposedContent: sol.DraftContent,
			DiffPreview:     diffText,
			CopyPackMD:      sol.CopyPackMD,
			State:           "staged",
		})
	}

	copyMD := sol.CopyPackMD
	if strings.TrimSpace(copyMD) == "" {
		copyMD = buildActionBriefMarkdown(l, ins, sol)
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
		Status:     ChangeSetInReview,
		Items:      items,
	}
	return svc.store.SaveChangeSet(cs)
}

// MergeChangeItem applies 3-way project.Merge3Text against liveOnDiskContent so
// concurrent edits to non-overlapping paragraphs merge cleanly while conflicting
// line edits return ErrConflict without overwriting user changes.
func MergeChangeItem(it ChangeItem, liveOnDiskContent string) (merged string, conflict bool) {
	if it.BaseContent == "" && liveOnDiskContent == "" {
		return it.ProposedContent, false
	}
	if liveOnDiskContent == it.BaseContent {
		return it.ProposedContent, false
	}
	mergedText, clean := project.Merge3Text(it.BaseContent, liveOnDiskContent, it.ProposedContent)
	return mergedText, !clean
}

// VerifyInsightEvidence enforces hardware-level anti-hallucination: every cited
// Evidence item MUST exist in snap with matching ContentHash and verbatim Excerpt.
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
		if sf.Readable && ev.Excerpt != "" && ev.Excerpt != "(空文档)" {
			if !strings.Contains(sf.Content, strings.TrimSuffix(ev.Excerpt, "…")) {
				return false
			}
		}
	}
	return true
}

func (svc *Service) diffCursors(loopID string, snap WorkspaceSnapshot) (int, error) {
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
	for _, line := range strings.Split(l.RubricMD, "\n") {
		clean := strings.TrimSpace(line)
		if !strings.Contains(clean, "忽略「") {
			continue
		}
		start := strings.Index(clean, "忽略「") + len("忽略「")
		end := strings.Index(clean[start:], "」")
		if end > 0 {
			pat := clean[start : start+end]
			if pat != "" && (strings.EqualFold(pat, cand.RuleID) || strings.Contains(cand.Title, pat)) {
				return true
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

	// 1. Cross-project & cross-document numerical/pricing/SLA contradictions
	if l.Domain == "kb" || l.Domain == "custom" || l.Domain == "sales" || l.Domain == "legal" {
		for _, cp := range snap.Conflicts {
			dedupe := fmt.Sprintf("conflict::%s::%s::%s", cp.Key, cp.Left.RelPath, cp.Right.RelPath)
			ev1 := Evidence{
				ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				ProjectID: cp.Left.ProjectID, ProjectTitle: cp.Left.ProjectTitle, Path: cp.Left.RelPath,
				LocatorKind: "lines", LocatorLabel: fmt.Sprintf("%s:L%d", cp.Left.RelPath, cp.Left.LineNum),
				LineStart: cp.Left.LineNum, LineEnd: cp.Left.LineNum,
				ContentHash: cp.Left.ContentHash, SpanHash: HashString(cp.Left.LineExcerpt),
				Excerpt: cp.Left.LineExcerpt, State: "current", ObservedAt: now,
			}
			ev2 := Evidence{
				ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				ProjectID: cp.Right.ProjectID, ProjectTitle: cp.Right.ProjectTitle, Path: cp.Right.RelPath,
				LocatorKind: "lines", LocatorLabel: fmt.Sprintf("%s:L%d", cp.Right.RelPath, cp.Right.LineNum),
				LineStart: cp.Right.LineNum, LineEnd: cp.Right.LineNum,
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

	// 2. Sales: Stalled late-stage deals & unfulfilled meeting commitments
	if l.Domain == "sales" || l.Domain == "custom" {
		for _, row := range snap.Rows {
			stage := row.Fields["stage"]
			lastContact := firstNonEmpty(row.Fields["last_contact"], row.Fields["updated_at"])
			client := firstNonEmpty(row.Fields["client"], row.Fields["title"])
			if client == "" || stage == "" {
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
				DedupeKey: fmt.Sprintf("stalled-deal::%s::%s::%s", row.ProjectID, row.RelPath, client),
				RuleID:    "sales-stalled-deal", Category: CategoryBigIdea, Priority: PriorityHigh,
				Title: fmt.Sprintf("重点商机「%s」处于%s阶段已停滞 %d 天", client, stage, stalledDays),
				Body: fmt.Sprintf("台账《%s》显示客户「%s」当前处于「%s」阶段，最近跟进记录停留在 %s（已超 %d 天未推进）[1]，存在商机降温与流失风险。",
					row.RelPath, client, stage, firstNonEmpty(lastContact, "未记录"), stalledDays),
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
		if !ok {
			continue
		}
		switch {
		case (l.Domain == "legal" || l.Domain == "custom") && fc.FactType == "liability_cap_clause" && fc.Presence == FactAbsent:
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
				Title: fmt.Sprintf("合同《%s》未约定违约赔偿责任上限", sf.RelPath),
				Body: fmt.Sprintf("已完整扫描《%s / %s》（共 %d 行）[1]，未检出任何赔偿总额上限或间接损失免责条款，履约争议时面临敞口风险。",
					sf.ProjectTitle, sf.RelPath, len(sf.Lines)),
				TimelineMD: fmt.Sprintf("1. **合同全文可读性校验**：确认《%s》全部 %d 行文本可读。\n2. **责任限制条款盘点**：`Fact Register` 核查结果为 `absent`（缺失赔偿上限条款）。", sf.RelPath, len(sf.Lines)),
				ProjectIDs: []string{sf.ProjectID},
				Citations:  []CitationRef{{Index: 1, EvidenceID: ev.ID, Claim: ev.LocatorLabel}},
				Evidence:   []Evidence{ev},
				Status:     InsightActive, CreatedAt: now, UpdatedAt: now,
			})

		case (l.Domain == "legal" || l.Domain == "sales") && fc.FactType == "renewal_notice_clause" && fc.Presence == FactPresent:
			exp := fc.Fields["expiry_date"]
			dt, ok := parseFlexibleDate(exp)
			if !ok {
				continue
			}
			daysLeft := int(dt.Sub(now).Hours() / 24.0)
			if daysLeft < -7 || daysLeft > 30 {
				continue
			}
			ev := Evidence{
				ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				ProjectID: sf.ProjectID, ProjectTitle: sf.ProjectTitle, Path: sf.RelPath,
				LocatorKind: "lines", LocatorLabel: sf.RelPath,
				ContentHash: sf.ContentHash, SpanHash: HashString(fc.EvidenceExcerpt),
				Excerpt: fc.EvidenceExcerpt, State: "current", ObservedAt: now,
			}
			out = append(out, Insight{
				ID: "ins_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				DedupeKey: "renewal-window::" + sf.ProjectID + "::" + sf.RelPath,
				RuleID:    "contract-renewal-cutoff", Category: CategoryBigIdea, Priority: PriorityHigh,
				Title: fmt.Sprintf("《%s》距自动续期/到期窗口仅剩 %d 天", sf.RelPath, daysLeft),
				Body: fmt.Sprintf("《%s》约定续期/截止日期为 %s（剩余 %d 天）[1]，需在通知窗口关闭前拍板续签、重新议价或发送书面终止函。",
					sf.RelPath, exp, daysLeft),
				TimelineMD: fmt.Sprintf("1. **抽取续期通知条款**：定位原文 `%s`。\n2. **核对当前日期窗口**：距 %s 仅 %d 天。", fc.EvidenceExcerpt, exp, daysLeft),
				ProjectIDs: []string{sf.ProjectID},
				Citations:  []CitationRef{{Index: 1, EvidenceID: ev.ID, Claim: sf.RelPath}},
				Evidence:   []Evidence{ev},
				Status:     InsightActive, CreatedAt: now, UpdatedAt: now,
			})

		case l.Domain == "sales" && fc.FactType == "client_commitment" && fc.Fields["status"] == "open":
			ev := Evidence{
				ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				ProjectID: sf.ProjectID, ProjectTitle: sf.ProjectTitle, Path: sf.RelPath,
				LocatorKind: "lines", LocatorLabel: sf.RelPath,
				ContentHash: sf.ContentHash, SpanHash: HashString(fc.EvidenceExcerpt),
				Excerpt: fc.EvidenceExcerpt, State: "current", ObservedAt: now,
			}
			out = append(out, Insight{
				ID: "ins_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				DedupeKey: "commitment::" + sf.ProjectID + "::" + fc.SpanHash[:12],
				RuleID:    "sales-commitment-overdue", Category: CategoryPapercut, Priority: PriorityMedium,
				Title: "纪要待兑现承诺：" + firstChars(fc.Fields["commitment"], 28),
				Body:  fmt.Sprintf("在《%s / %s》中记录了待办客户承诺「%s」[1]，目前仍处于未闭环状态。", sf.ProjectTitle, sf.RelPath, fc.Fields["commitment"]),
				TimelineMD: "1. **扫描沟通纪要**：检出未勾选完成的客户承诺事项。\n2. **核对原文片段**：确认尚未标记闭环。",
				ProjectIDs: []string{sf.ProjectID},
				Citations:  []CitationRef{{Index: 1, EvidenceID: ev.ID, Claim: sf.RelPath}},
				Evidence:   []Evidence{ev},
				Status:     InsightActive, CreatedAt: now, UpdatedAt: now,
			})

		case l.Domain == "code" && fc.FactType == "debt_marker":
			ev := Evidence{
				ID: "ev_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				ProjectID: sf.ProjectID, ProjectTitle: sf.ProjectTitle, Path: sf.RelPath,
				LocatorKind: "lines", LocatorLabel: fmt.Sprintf("%s:L%s", sf.RelPath, fc.Fields["line"]),
				ContentHash: sf.ContentHash, SpanHash: HashString(fc.EvidenceExcerpt),
				Excerpt: fc.EvidenceExcerpt, State: "current", ObservedAt: now,
			}
			out = append(out, Insight{
				ID: "ins_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""), LoopID: l.ID,
				DedupeKey: "code-debt::" + sf.ProjectID + "::" + fc.SpanHash[:12],
				RuleID:    "code-debt-marker", Category: CategoryPapercut, Priority: PriorityLow,
				Title: fmt.Sprintf("待清理工程风险标记（%s:L%s）", sf.RelPath, fc.Fields["line"]),
				Body:  fmt.Sprintf("文件 `%s` 第 %s 行遗留 `%s` 风险标记 [1]，建议排期收敛或补充防回归测试。", sf.RelPath, fc.Fields["line"], fc.Fields["kind"]),
				TimelineMD: "1. **扫描源码与工程文档**：定位遗留的 TODO/FIXME 标记并核对原文哈希。",
				ProjectIDs: []string{sf.ProjectID},
				Citations:  []CitationRef{{Index: 1, EvidenceID: ev.ID, Claim: ev.LocatorLabel}},
				Evidence:   []Evidence{ev},
				Status:     InsightActive, CreatedAt: now, UpdatedAt: now,
			})
		}
	}

	// 4. Ops: Overdue receivables & open customer feedback items
	if l.Domain == "ops" || l.Domain == "custom" {
		for _, row := range snap.Rows {
			payStatus := strings.ToLower(row.Fields["payment_status"])
			due := row.Fields["due_date"]
			client := firstNonEmpty(row.Fields["client"], row.Fields["title"], row.Fields["issue"])
			if client != "" && due != "" && containsAny(payStatus, "未付", "逾期", "unpaid", "overdue") {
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
						DedupeKey: fmt.Sprintf("overdue-ar::%s::%s::%s", row.ProjectID, row.RelPath, client),
						RuleID:    "ops-overdue-receivable", Category: CategoryBigIdea, Priority: PriorityHigh,
						Title: fmt.Sprintf("应收款项「%s」已逾期 %d 天未结清", client, days),
						Body:  fmt.Sprintf("《%s》显示「%s」应付日期为 %s（已逾期 %d 天，金额 %s）[1]，建议尽快对账并发送分级催收通知。", row.RelPath, client, due, days, firstNonEmpty(row.Fields["amount"], "见台账")),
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

func buildContrastingSolutions(ins Insight, snap WorkspaceSnapshot) []Solution {
	filesByKey := map[string]ScannedFile{}
	for _, f := range snap.Files {
		filesByKey[f.ProjectID+"::"+f.RelPath] = f
	}

	var targetPID, targetPath, baseText string
	if len(ins.Evidence) > 0 {
		targetPID = ins.Evidence[0].ProjectID
		targetPath = ins.Evidence[0].Path
		if sf, ok := filesByKey[targetPID+"::"+targetPath]; ok {
			baseText = sf.Content
		}
	}
	scopeA := "Small"
	if len(ins.ProjectIDs) > 1 {
		scopeA = "Medium"
	}

	switch ins.RuleID {
	case "cross-doc-number-conflict":
		// Option A: Align secondary doc directly to primary doc via Proposal Diff!
		draftA := baseText
		targetB := targetPath
		pidB := targetPID
		if len(ins.Evidence) >= 2 {
			pidB = ins.Evidence[1].ProjectID
			targetB = ins.Evidence[1].Path
			if sfB, ok := filesByKey[pidB+"::"+targetB]; ok {
				draftA = sfB.Content + fmt.Sprintf("\n\n> [口径对齐修订] 已与《%s / %s》统一核准口径（原引用：%s）。\n",
					ins.Evidence[0].ProjectTitle, ins.Evidence[0].Path, ins.Evidence[0].Excerpt)
			}
		}
		solA := Solution{
			InsightID: ins.ID, Label: "A", Recommended: true,
			Title:           "统一对齐两处文档数值口径（生成修订提案 Diff）",
			Summary:         "以主规范文档为准生成项目文档修订提案，消除跨项目对外报价或 SLA 口径打架。",
			SpecMD:          "### 方案 A（推荐）：统一现行文档口径\n1. 对存在偏差的文档生成三路合并修订提案；\n2. 保留修订说明以便团队成员复核历史变更原因。",
			ValueHypothesis: "降低跨文档数值/口径冲突组数至 0",
			Scope:           scopeA, Risk: "Low",
			DeliverableKind: DeliverProposalDiff,
			TargetProjectID: pidB, TargetPath: targetB, DraftContent: draftA,
		}
		solA.CopyPackMD = buildActionBriefMarkdown(Loop{Title: "口径对齐"}, ins, solA)

		draftB := baseText
		if draftB != "" {
			draftB = "> ⚠️ **排他适用说明**：本文档仅适用于历史存量批次，新签业务请以最新标准手册为准。\n\n" + draftB
		}
		solB := Solution{
			InsightID: ins.ID, Label: "B", Recommended: false,
			Title:           "保留双轨数值，在旧文档顶部补充适用范围排他说明",
			Summary:         "不改动历史数值，仅在文档首部插入存量/增量适用边界批注，适合新老客群分档计费场景。",
			SpecMD:          "### 方案 B（备选）：标注适用边界\n1. 维持原文档数字不变；\n2. 在文档顶部增加排他适用提示，防止销售或客服误用。",
			ValueHypothesis: "明确新老口径边界，零历史数据改动风险",
			Scope:           "Small", Risk: "Low",
			DeliverableKind: DeliverProposalDiff,
			TargetProjectID: targetPID, TargetPath: targetPath, DraftContent: draftB,
		}
		solB.CopyPackMD = buildActionBriefMarkdown(Loop{Title: "排他说明"}, ins, solB)
		return []Solution{solA, solB}

	case "legal-missing-liability-cap":
		draftA := baseText
		if draftA != "" {
			draftA = strings.TrimRight(draftA, "\n") + "\n\n## 违约责任限制条款（新增修订）\n双方确认，除因故意或重大过失造成的人身损害及保密义务违约外，任一方在本合同项下承担的累计赔偿责任总额不超过本合同已实际支付款项总额的 100%，且互不承担间接损失或预期利益损失。\n"
		}
		solA := Solution{
			InsightID: ins.ID, Label: "A", Recommended: true,
			Title:           "增补标准「累计赔偿总额 100% 封顶 + 间接损失免责」条款",
			Summary:         "在合同末尾生成标准双边对等责任上限修订提案，一步封堵无限连带赔偿敞口。",
			SpecMD:          "### 方案 A（推荐）：增补双边对等赔偿上限条款\n- 设定累计赔偿上限为已付款项总额 100%；\n- 明确排除间接损失与预期利润损失。",
			ValueHypothesis: "消除缺少赔偿责任上限的合同敞口（-1 份）",
			Scope:           "Small", Risk: "Low",
			DeliverableKind: DeliverProposalDiff,
			TargetProjectID: targetPID, TargetPath: targetPath, DraftContent: draftA,
		}
		solA.CopyPackMD = buildActionBriefMarkdown(Loop{Title: "合同条款风控"}, ins, solA)

		solB := Solution{
			InsightID: ins.ID, Label: "B", Recommended: false,
			Title:           "生成《补充协议审同沟通要点包》（不直接改原合同正文）",
			Summary:         "导出法务审同谈判底线与可退让区间（100% ~ 200% 封顶话术），复制交商务沟通。",
			SpecMD:          "### 方案 B（备选）：商务审同沟通话术包\n- 首选争取已付金额 100% 封顶；\n- 若对方强势，底线可退让至合同总额 150% 封顶。",
			ValueHypothesis: "保持原件不动，为商务谈判提供标准化让步边界",
			Scope:           "Small", Risk: "Low",
			DeliverableKind: DeliverCopyPack,
			TargetProjectID: targetPID,
		}
		solB.CopyPackMD = buildActionBriefMarkdown(Loop{Title: "审同沟通包"}, ins, solB)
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
		solA.CopyPackMD = buildActionBriefMarkdown(Loop{Title: "专项闭环"}, ins, solA)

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
		solB.CopyPackMD = buildActionBriefMarkdown(Loop{Title: "交互定制"}, ins, solB)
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

func synthesizeLoopHealth(l Loop, active []Insight, metrics []MetricResult, snap WorkspaceSnapshot) (string, string) {
	_ = l
	if len(snap.Files) == 0 {
		return HealthHealthy, "当前巡检范围内暂无文档或台账数据。"
	}
	crit, high := 0, 0
	for _, ins := range active {
		switch ins.Priority {
		case PriorityCritical:
			crit++
		case PriorityHigh:
			high++
		}
	}
	regressed := 0
	for _, mr := range metrics {
		if mr.HasDelta && mr.Delta > 0 {
			regressed++
		}
	}
	switch {
	case crit > 0:
		return HealthAtRisk, fmt.Sprintf("检出 %d 项高危风险与 %d 项重点待办需尽快拍板。", crit, high)
	case high > 0 || regressed > 0:
		return HealthAttention, fmt.Sprintf("共有 %d 项待改进建议（含 %d 项高优先级事项）。", len(active), high)
	case len(active) > 0:
		return HealthHealthy, fmt.Sprintf("核心指标平稳，剩余 %d 项局部细节毛刺可按需处理。", len(active))
	default:
		return HealthHealthy, fmt.Sprintf("已核查 %d 个项目共 %d 份文件，各项指标均处于健康基线。", len(snap.Projects), len(snap.Files))
	}
}

func hasMetricRegression(specs []MetricSpec, results []MetricResult) bool {
	dirByID := map[string]string{}
	for _, sp := range specs {
		dirByID[sp.ID] = sp.Def.Direction
	}
	for _, r := range results {
		if !r.HasDelta {
			continue
		}
		dir := dirByID[r.SpecID]
		if (dir == "down" && r.Delta > 0) || (dir == "up" && r.Delta < 0) {
			return true
		}
	}
	return false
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

func (svc *Service) commitGateClosed(l Loop, rec RunRecord) error {
	next := rec.FinishedAt.Add(time.Duration(max(l.IntervalSec, 3600)) * time.Second)
	return svc.store.write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(id,loop_id,kind,status,gate_reason,tokens_used,new_insights,summary,started_at,finished_at)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			rec.ID, rec.LoopID, rec.Kind, rec.Status, rec.GateReason, 0, 0, rec.Summary,
			rec.StartedAt.Unix(), rec.FinishedAt.Unix()); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE loops SET run_count=run_count+1, last_run_at=?, next_run_at=?, updated_at=? WHERE id=?`,
			rec.FinishedAt.Unix(), next.Unix(), rec.FinishedAt.Unix(), l.ID)
		return err
	})
}

func (svc *Service) commitFullRun(
	l Loop,
	snap WorkspaceSnapshot,
	rec RunRecord,
	metrics []MetricResult,
	existingActive []Insight,
	stillPresent map[string]Insight,
	finalActive []Insight,
	health, healthReason string,
	filteredCount int,
) error {
	nowUnix := rec.FinishedAt.Unix()
	nextUnix := rec.FinishedAt.Add(time.Duration(max(l.IntervalSec, 3600)) * time.Second).Unix()

	return svc.store.write(func(tx *sql.Tx) error {
		// 1. Mark previously active insights whose underlying root cause vanished as resolved!
		for _, ex := range existingActive {
			if _, ok := stillPresent[ex.DedupeKey]; !ok {
				if _, err := tx.Exec("UPDATE insights SET status=?, updated_at=? WHERE id=?", InsightResolved, nowUnix, ex.ID); err != nil {
					return err
				}
			}
		}

		// 2. Persist verified Evidence, Insights, and upfront Solutions.
		for _, ins := range finalActive {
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
			if _, err := tx.Exec(`INSERT INTO insights(
				id,loop_id,dedupe_key,rule_id,category,priority,title,body,timeline_md,
				project_ids_json,citations_json,status,liked,rank,rev,created_at,updated_at
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,1,?,?)
			ON CONFLICT(loop_id,dedupe_key) DO UPDATE SET
				category=excluded.category, priority=excluded.priority, title=excluded.title,
				body=excluded.body, timeline_md=excluded.timeline_md,
				project_ids_json=excluded.project_ids_json, citations_json=excluded.citations_json,
				status='active', rank=excluded.rank, rev=insights.rev+1, updated_at=excluded.updated_at`,
				ins.ID, l.ID, ins.DedupeKey, ins.RuleID, ins.Category, ins.Priority,
				ins.Title, ins.Body, ins.TimelineMD, string(pidsRaw), string(citesRaw),
				InsightActive, boolInt(ins.Liked), ins.Rank, nowUnix, nowUnix,
			); err != nil {
				return err
			}

			var persistedID string
			if err := tx.QueryRow("SELECT id FROM insights WHERE loop_id=? AND dedupe_key=?", l.ID, ins.DedupeKey).Scan(&persistedID); err != nil {
				return err
			}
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
					scope,risk,deliverable_kind,target_project_id,target_path,draft_content,copy_pack_md,rev,origin,created_at,updated_at
				) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,1,'agent',?,?)
				ON CONFLICT(insight_id,label) DO NOTHING`,
					sol.ID, persistedID, sol.Label, sol.Title, boolInt(sol.Recommended), sol.Summary, sol.SpecMD,
					sol.ValueHypothesis, sol.Scope, sol.Risk, sol.DeliverableKind,
					sol.TargetProjectID, sol.TargetPath, sol.DraftContent, sol.CopyPackMD, nowUnix, nowUnix,
				); err != nil {
					return err
				}
			}
		}

		// 3. Persist deterministic MetricResults.
		if err := persistMetricResultsTx(tx, metrics); err != nil {
			return err
		}

		// 4. Atomically advance per-source cursors ONLY inside the same transaction!
		if _, err := tx.Exec("DELETE FROM cursors WHERE loop_id=?", l.ID); err != nil {
			return err
		}
		for _, f := range snap.Files {
			if _, err := tx.Exec(`INSERT INTO cursors(loop_id,source_key,content_hash,mod_unix,updated_at) VALUES (?,?,?,?,?)`,
				l.ID, f.SourceKey, f.ContentHash, f.ModTime.Unix(), nowUnix); err != nil {
				return err
			}
		}

		// 5. Record RunRecord & update Loop health/counters.
		if _, err := tx.Exec(`INSERT INTO runs(id,loop_id,kind,status,gate_reason,tokens_used,new_insights,summary,started_at,finished_at)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			rec.ID, l.ID, rec.Kind, rec.Status, rec.GateReason, rec.TokensUsed, rec.NewInsights, rec.Summary,
			rec.StartedAt.Unix(), nowUnix); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE loops SET
			health=?, health_reason=?, filtered_count=?, run_count=run_count+1,
			last_run_at=?, next_run_at=?, updated_at=?
			WHERE id=?`,
			health, healthReason, filteredCount, nowUnix, nextUnix, nowUnix, l.ID,
		)
		return err
	})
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
