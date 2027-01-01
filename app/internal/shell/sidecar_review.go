package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

// ==================== FEATURE #05: EARLY-CORRECTION SIDECAR CARD ====================
//
// Surfaces a non-blocking "First 3 Samples + Implicit Criteria" review card
// while a batch research/search/read turn is running, via two entry paths:
//   1. Explicit: MCP `report_early_samples` or `PublishEarlyAssumptionReview`.
//   2. Automatic: `ObserveBatchToolProgress` after >= 3 repeated search/read/fetch
//      calls in a single turn.
//
// All per-Shell state lives in `sidecarReviewExt(s)` (sync.Map) so the core
// Shell struct stays lean and merge-conflict free.

// EarlySampleItem represents one early sample discovered during a batch run.
type EarlySampleItem struct {
	Title   string `json:"title"`
	Summary string `json:"summary,omitempty"`
	Status  string `json:"status"` // "included" | "borderline" | "excluded"
	Reason  string `json:"reason,omitempty"`
}

// AssumptionAlternative describes a quick refinement direction the user can
// preview and inject mid-flight without pausing the agent.
type AssumptionAlternative struct {
	ID               string   `json:"id"`
	Label            string   `json:"label"`
	SteerInstruction string   `json:"steer_instruction"`
	AffectedTitles   []string `json:"affected_titles,omitempty"`
}

// EarlyAssumptionReview holds the live state of one early-correction sidecar card.
type EarlyAssumptionReview struct {
	ID           string                  `json:"id"`
	SessionID    string                  `json:"session_id"`
	TurnID       uint64                  `json:"turn_id,omitempty"`
	Criteria     string                  `json:"criteria"`
	Question     string                  `json:"question,omitempty"`
	Samples      []EarlySampleItem       `json:"samples"`
	Alternatives []AssumptionAlternative `json:"alternatives,omitempty"`
	PreviewAltID string                  `json:"preview_alt_id,omitempty"`
	Applied      bool                    `json:"applied,omitempty"`
	AppliedLabel string                  `json:"applied_label,omitempty"`
	Dismissed    bool                    `json:"dismissed,omitempty"`
	CreatedAt    time.Time               `json:"created_at"`
}

type batchToolTracker struct {
	count       int
	synthesized bool
	samples     []EarlySampleItem
	seenKeys    map[string]bool
	toolsUsed   map[string]bool
}

type sidecarReviewState struct {
	mu        sync.Mutex
	reviews   map[string]*EarlyAssumptionReview
	turnBatch map[string]*batchToolTracker
	turnEpoch map[string]uint64
}

var (
	sidecarReviewExts sync.Map // *Shell -> *sidecarReviewState
	sidecarReviewSeq  atomic.Uint64
)

func sidecarReviewExt(s *Shell) *sidecarReviewState {
	if s == nil {
		return &sidecarReviewState{
			reviews:   map[string]*EarlyAssumptionReview{},
			turnBatch: map[string]*batchToolTracker{},
			turnEpoch: map[string]uint64{},
		}
	}
	if v, ok := sidecarReviewExts.Load(s); ok {
		return v.(*sidecarReviewState)
	}
	st := &sidecarReviewState{
		reviews:   map[string]*EarlyAssumptionReview{},
		turnBatch: map[string]*batchToolTracker{},
		turnEpoch: map[string]uint64{},
	}
	actual, _ := sidecarReviewExts.LoadOrStore(s, st)
	return actual.(*sidecarReviewState)
}

func (s *Shell) cleanupSidecarReviewState() {
	if s == nil {
		return
	}
	sidecarReviewExts.Delete(s)
}

func currentSidecarTurnLocked(st *sidecarReviewState, sid string) uint64 {
	if st.turnEpoch == nil {
		st.turnEpoch = map[string]uint64{}
	}
	cur := st.turnEpoch[sid]
	if cur == 0 {
		cur = 1
		st.turnEpoch[sid] = cur
	}
	return cur
}

func (s *Shell) resolveSidecarSessID(sessionID string) string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" && s != nil {
		sid = strings.TrimSpace(s.activeSessID())
	}
	if sid == "" {
		sid = mainSessionID
	}
	return sid
}

func normalizeEarlySampleStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return ""
	case "included", "include", "in", "keep":
		return "included"
	case "borderline", "maybe", "uncertain", "edge":
		return "borderline"
	case "excluded", "exclude", "out", "drop":
		return "excluded"
	default:
		return ""
	}
}

func cloneEarlyAssumptionReview(r *EarlyAssumptionReview) EarlyAssumptionReview {
	if r == nil {
		return EarlyAssumptionReview{}
	}
	cp := *r
	cp.Samples = slices.Clone(r.Samples)
	if len(r.Alternatives) > 0 {
		cp.Alternatives = make([]AssumptionAlternative, len(r.Alternatives))
		for i, a := range r.Alternatives {
			a.AffectedTitles = slices.Clone(a.AffectedTitles)
			cp.Alternatives[i] = a
		}
	}
	return cp
}

// PublishEarlyAssumptionReview publishes or replaces the active non-blocking
// early-correction sidecar card for sessionID. Safe to call from any goroutine.
func (s *Shell) PublishEarlyAssumptionReview(sessionID string, review EarlyAssumptionReview) EarlyAssumptionReview {
	if s == nil {
		return review
	}
	sid := s.resolveSidecarSessID(sessionID)
	if strings.TrimSpace(review.ID) == "" {
		review.ID = fmt.Sprintf("ear-%d", sidecarReviewSeq.Add(1))
	}
	review.SessionID = sid
	if review.CreatedAt.IsZero() {
		review.CreatedAt = time.Now()
	}
	review.Criteria = strings.TrimSpace(review.Criteria)
	review.Question = strings.TrimSpace(review.Question)
	for i := range review.Samples {
		review.Samples[i].Title = strings.TrimSpace(review.Samples[i].Title)
		review.Samples[i].Summary = strings.TrimSpace(review.Samples[i].Summary)
		review.Samples[i].Reason = strings.TrimSpace(review.Samples[i].Reason)
		review.Samples[i].Status = normalizeEarlySampleStatus(review.Samples[i].Status)
	}
	for i := range review.Alternatives {
		if strings.TrimSpace(review.Alternatives[i].ID) == "" {
			review.Alternatives[i].ID = fmt.Sprintf("alt-%d", i+1)
		}
		review.Alternatives[i].Label = strings.TrimSpace(review.Alternatives[i].Label)
		review.Alternatives[i].SteerInstruction = strings.TrimSpace(review.Alternatives[i].SteerInstruction)
	}

	st := sidecarReviewExt(s)
	st.mu.Lock()
	review.TurnID = currentSidecarTurnLocked(st, sid)
	stored := cloneEarlyAssumptionReview(&review)
	st.reviews[sid] = &stored
	// Mark batch tracker synthesized so the automatic observer won't overwrite
	// an explicit review emitted during the same turn.
	tr := st.turnBatch[sid]
	if tr == nil {
		tr = &batchToolTracker{seenKeys: map[string]bool{}, toolsUsed: map[string]bool{}}
		st.turnBatch[sid] = tr
	}
	tr.synthesized = true
	out := cloneEarlyAssumptionReview(&stored)
	st.mu.Unlock()

	if s.panel != nil {
		s.onMain(func() { s.invalidate() })
	} else {
		s.invalidate()
	}
	return out
}

// ReportEarlySamples implements mcpserver.EarlySamplesController so agents can
// emit their active selection criteria + first 2-3 samples without pausing.
func (s *Shell) ReportEarlySamples(_ context.Context, sessionID string, req mcpserver.EarlySamplesRequest) (string, error) {
	samples := make([]EarlySampleItem, 0, len(req.Samples))
	for _, it := range req.Samples {
		if strings.TrimSpace(it.Title) == "" {
			continue
		}
		samples = append(samples, EarlySampleItem{
			Title:   it.Title,
			Summary: it.Summary,
			Status:  normalizeEarlySampleStatus(it.Status),
			Reason:  it.Reason,
		})
	}
	if len(samples) == 0 {
		return "", fmt.Errorf("at least one sample with a non-empty title is required")
	}
	alts := make([]AssumptionAlternative, 0, len(req.Alternatives))
	for i, a := range req.Alternatives {
		if strings.TrimSpace(a.Label) == "" || strings.TrimSpace(a.SteerInstruction) == "" {
			continue
		}
		id := strings.TrimSpace(a.ID)
		if id == "" {
			id = fmt.Sprintf("alt-%d", i+1)
		}
		alts = append(alts, AssumptionAlternative{
			ID:               id,
			Label:            a.Label,
			SteerInstruction: a.SteerInstruction,
			AffectedTitles:   slices.Clone(a.AffectedTitles),
		})
	}
	rev := s.PublishEarlyAssumptionReview(sessionID, EarlyAssumptionReview{
		Criteria:     req.Criteria,
		Question:     req.Question,
		Samples:      samples,
		Alternatives: alts,
	})
	return fmt.Sprintf("published early assumption review %s (%d samples, non-blocking); continue running unless the user injects a steer", rev.ID, len(rev.Samples)), nil
}

// ActiveEarlyAssumptionReview returns the current non-dismissed review for sessionID.
func (s *Shell) ActiveEarlyAssumptionReview(sessionID string) (EarlyAssumptionReview, bool) {
	if s == nil {
		return EarlyAssumptionReview{}, false
	}
	sid := s.resolveSidecarSessID(sessionID)
	st := sidecarReviewExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	r := st.reviews[sid]
	if r == nil || r.Dismissed {
		return EarlyAssumptionReview{}, false
	}
	return cloneEarlyAssumptionReview(r), true
}

// isBatchResearchTool reports whether toolName is a repeated search/read/fetch
// tool eligible for automatic 3-sample early assumption synthesis.
func isBatchResearchTool(toolName string) bool {
	base := normalizedToolName(toolName)
	switch base {
	case "web_search", "web_fetch", "fetch", "read", "read_file", "view_file",
		"grep", "search", "find", "glob", "ls", "list_dir",
		"note_search", "web_browse", "browser_snapshot", "browser_get_text",
		"hashline_read", "memory":
		return true
	}
	return strings.Contains(base, "search") || strings.Contains(base, "fetch") || strings.HasPrefix(base, "read_")
}

func extractBatchSampleTitle(toolName string, input map[string]any, idx int) string {
	for _, key := range []string{"query", "q", "pattern", "url", "path", "file_path", "file", "topic", "keyword", "target", "title"} {
		if raw, ok := input[key]; ok {
			if str, ok := raw.(string); ok {
				str = strings.TrimSpace(str)
				if str != "" {
					return truncateRunes(strings.Join(strings.Fields(str), " "), 64, "…")
				}
			}
		}
	}
	base := normalizedToolName(toolName)
	if base == "" {
		base = "sample"
	}
	return fmt.Sprintf("%s #%d", base, idx)
}

// observeToolEndBatchProgress bridges ToolEnd trace/step hooks into
// ObserveBatchToolProgress by decoding raw JSON args when present.
func (s *Shell) observeToolEndBatchProgress(sessionID, toolName, argsJSON, result string, isErr bool) {
	if s == nil || isErr || !isBatchResearchTool(toolName) {
		return
	}
	var input map[string]any
	if strings.TrimSpace(argsJSON) != "" {
		_ = json.Unmarshal([]byte(argsJSON), &input)
	}
	s.ObserveBatchToolProgress(sessionID, toolName, input, result)
}

// ObserveBatchToolProgress tracks repeated search/read/fetch calls within a
// single turn and automatically synthesizes a non-blocking EarlyAssumptionReview
// once >= 3 calls complete and no review card has been emitted for this turn.
func (s *Shell) ObserveBatchToolProgress(sessionID, toolName string, input map[string]any, outputSummary string) bool {
	if s == nil || !isBatchResearchTool(toolName) {
		return false
	}
	sid := s.resolveSidecarSessID(sessionID)
	base := normalizedToolName(toolName)

	st := sidecarReviewExt(s)
	st.mu.Lock()
	tr := st.turnBatch[sid]
	if tr == nil {
		tr = &batchToolTracker{seenKeys: map[string]bool{}, toolsUsed: map[string]bool{}}
		st.turnBatch[sid] = tr
	}
	if tr.synthesized {
		st.mu.Unlock()
		return false
	}
	tr.count++
	tr.toolsUsed[base] = true
	title := extractBatchSampleTitle(toolName, input, tr.count)
	key := strings.ToLower(base + ":" + title)
	summary := truncateRunes(strings.Join(strings.Fields(strings.TrimSpace(outputSummary)), " "), 96, "…")
	if summary == "" {
		summary = fmt.Sprintf("via %s", base)
	}
	if !tr.seenKeys[key] && len(tr.samples) < 3 {
		tr.seenKeys[key] = true
		tr.samples = append(tr.samples, EarlySampleItem{
			Title:   title,
			Summary: summary,
			Status:  "", // never fabricate an assessment status on auto-captured samples
		})
	}
	if tr.count < 3 {
		st.mu.Unlock()
		return false
	}
	curTurn := currentSidecarTurnLocked(st, sid)
	// If an active non-dismissed review already exists for THIS turn, do not overwrite.
	if cur := st.reviews[sid]; cur != nil && !cur.Dismissed && cur.TurnID == curTurn {
		tr.synthesized = true
		st.mu.Unlock()
		return false
	}

	samples := slices.Clone(tr.samples)
	if len(samples) == 0 {
		samples = []EarlySampleItem{{Title: title, Summary: summary}}
	}
	var lastTitles []string
	if n := len(samples); n > 0 {
		lastTitles = []string{samples[n-1].Title}
	}
	var laterTitles []string
	for i := 1; i < len(samples); i++ {
		laterTitles = append(laterTitles, samples[i].Title)
	}
	if len(laterTitles) == 0 && len(samples) > 0 {
		laterTitles = []string{samples[0].Title}
	}

	tr.synthesized = true
	review := EarlyAssumptionReview{
		ID:        fmt.Sprintf("ear-auto-%d", sidecarReviewSeq.Add(1)),
		SessionID: sid,
		TurnID:    curTurn,
		Criteria: s.tr(
			fmt.Sprintf("已自动捕获本轮前 %d 条检索/读取样本（默认按相关性与中英文全量来源采集）", len(samples)),
			fmt.Sprintf("Auto-captured first %d batch lookup samples (broad relevance across all sources)", len(samples)),
		),
		Question: s.tr(
			"当前隐含筛选口径是否符合预期？可随时预览影响并注入纠偏，主任务不会暂停。",
			"Do these implicit criteria match what you want? Preview & steer anytime without pausing.",
		),
		Samples: samples,
		Alternatives: []AssumptionAlternative{
			{
				ID:               "high-confidence",
				Label:            s.tr("仅保留今天可直接体验/高置信项", "Only directly usable / high-confidence items"),
				SteerInstruction: s.tr("纠偏口径：后续批量检索仅保留今天可直接体验或可验证的高置信条目，剔除预告、概念或二手转述。", "Steer criteria: keep only directly usable, high-confidence verified items; drop teasers or second-hand summaries."),
				AffectedTitles:   lastTitles,
			},
			{
				ID:               "zh-only",
				Label:            s.tr("缩小范围只看中文资料", "Narrow to Chinese sources only"),
				SteerInstruction: s.tr("纠偏口径：缩小检索范围，仅保留中文一手资料与中文官方文档，跳过冗余英文内容。", "Steer criteria: narrow scope to primary Chinese-language sources and official docs only."),
				AffectedTitles:   laterTitles,
			},
			{
				ID:               "primary-only",
				Label:            s.tr("只保留官方一手来源", "Official primary sources only"),
				SteerInstruction: s.tr("纠偏口径：只采用官方仓库、文档或一手公告作为依据，忽略社区转载与聚合站。", "Steer criteria: restrict evidence strictly to official repos, docs, or primary announcements."),
				AffectedTitles:   lastTitles,
			},
		},
		CreatedAt: time.Now(),
	}
	st.reviews[sid] = &review
	st.mu.Unlock()

	if s.panel != nil {
		s.onMain(func() { s.invalidate() })
	} else {
		s.invalidate()
	}
	return true
}

// resetEarlySidecarTurn advances the per-session turn epoch, resets the
// per-turn batch tool counter, and retires/dismisses any stale sidecar review
// from the finished turn so it never suppresses the next turn's auto-reviews
// or starts stray turns if clicked late.
func (s *Shell) resetEarlySidecarTurn(sessionID string) {
	if s == nil {
		return
	}
	sid := s.resolveSidecarSessID(sessionID)
	st := sidecarReviewExt(s)
	st.mu.Lock()
	finishedTurn := currentSidecarTurnLocked(st, sid)
	st.turnEpoch[sid] = finishedTurn + 1
	delete(st.turnBatch, sid)
	retired := false
	if r := st.reviews[sid]; r != nil && !r.Dismissed && r.TurnID <= finishedTurn {
		r.Dismissed = true
		retired = true
	}
	st.mu.Unlock()
	if retired {
		s.invalidate()
	}
}

func (s *Shell) isSidecarSessionRunning(sid string) bool {
	if s == nil {
		return false
	}
	if sid == s.activeSessID() {
		return s.chat.running
	}
	if cst := s.sess.cache[sid]; cst != nil {
		return cst.running
	}
	return false
}

// PreviewEarlySidecarAlternative toggles previewing the sample impact of altID.
func (s *Shell) PreviewEarlySidecarAlternative(sessionID, altID string) bool {
	if s == nil {
		return false
	}
	sid := s.resolveSidecarSessID(sessionID)
	st := sidecarReviewExt(s)
	st.mu.Lock()
	r := st.reviews[sid]
	if r == nil || r.Dismissed {
		st.mu.Unlock()
		return false
	}
	if r.PreviewAltID == altID {
		r.PreviewAltID = ""
	} else {
		r.PreviewAltID = altID
	}
	st.mu.Unlock()
	s.invalidate()
	return true
}

// DismissEarlySidecarReview hides the sidecar card without disturbing the agent run.
func (s *Shell) DismissEarlySidecarReview(sessionID string) bool {
	if s == nil {
		return false
	}
	sid := s.resolveSidecarSessID(sessionID)
	st := sidecarReviewExt(s)
	st.mu.Lock()
	r := st.reviews[sid]
	if r == nil {
		st.mu.Unlock()
		return false
	}
	r.Dismissed = true
	st.mu.Unlock()
	s.invalidate()
	return true
}

// InjectEarlySidecarSteer sends the chosen alternative's SteerInstruction into
// the currently running turn (never starting a stray turn on an idle session
// or stale card) and marks Applied=true ONLY after steer delivery succeeds.
func (s *Shell) InjectEarlySidecarSteer(sessionID, altID string) (string, bool) {
	if s == nil {
		return "", false
	}
	sid := s.resolveSidecarSessID(sessionID)
	st := sidecarReviewExt(s)
	st.mu.Lock()
	r := st.reviews[sid]
	curTurn := currentSidecarTurnLocked(st, sid)
	if r == nil || r.Dismissed || r.TurnID != curTurn {
		st.mu.Unlock()
		return "", false
	}
	var chosen *AssumptionAlternative
	for i := range r.Alternatives {
		if r.Alternatives[i].ID == altID || (altID == "" && i == 0) {
			chosen = &r.Alternatives[i]
			break
		}
	}
	if chosen == nil || strings.TrimSpace(chosen.SteerInstruction) == "" {
		st.mu.Unlock()
		return "", false
	}
	reviewID := r.ID
	chosenID := chosen.ID
	instruction := chosen.SteerInstruction
	label := chosen.Label
	st.mu.Unlock()

	// Never start a stray turn if the turn has already finished or cannot run.
	if !s.isSidecarSessionRunning(sid) {
		return "", false
	}
	if sid == s.activeSessID() {
		if s.needsSetup() || s.taskControlError(sid) != nil {
			return "", false
		}
	}
	if err := s.deliverSidecarSteer(sid, instruction); err != nil {
		if s.IsConsoleVisible() {
			s.consoleToast(s.tr("纠偏注入失败：", "Steer injection failed: ") + err.Error())
		}
		return "", false
	}

	st.mu.Lock()
	if cur := st.reviews[sid]; cur != nil && cur.ID == reviewID && cur.TurnID == curTurn && !cur.Dismissed {
		cur.PreviewAltID = chosenID
		cur.Applied = true
		cur.AppliedLabel = label
	}
	st.mu.Unlock()

	if s.IsConsoleVisible() {
		s.consoleToast(s.tr("已注入纠偏口径：", "Steer injected: ") + label)
	}
	s.invalidate()
	return instruction, true
}

// deliverSidecarSteer sends instruction directly through the running backend's
// SteeringController without wiping the user's composer draft or starting a
// new idle turn.
func (s *Shell) deliverSidecarSteer(sessionID, instruction string) error {
	if s == nil || strings.TrimSpace(instruction) == "" {
		return fmt.Errorf("empty steer instruction")
	}
	sid := s.resolveSidecarSessID(sessionID)
	b := s.existingSessionBackend(sid)
	if b == nil {
		return fmt.Errorf("session backend unavailable")
	}
	sc, ok := b.(agent.SteeringController)
	if !ok || sc == nil {
		return fmt.Errorf("backend does not support mid-turn steering")
	}
	return sc.Steer(instruction, nil)
}

// renderEarlySidecarCard mounts the non-blocking "First 3 Samples + Implicit Criteria"
// sidecar card in Chat / Board / Workbench active progress areas.
func (s *Shell) renderEarlySidecarCard(sessionID string) {
	rev, ok := s.ActiveEarlyAssumptionReview(sessionID)
	if !ok {
		return
	}
	accent := s.consoleAccent()
	sid := rev.SessionID

	if rev.Applied {
		ui.Row().Key("ear-done-"+rev.ID).Style(
			style.Width(style.Fill), style.Padding(8, 14), style.Radius(999), style.Gap(8), style.Align(style.Center),
			style.Background(theme.OkBg), style.BorderWidth(1), style.BorderColor(theme.OkFg.Alpha(0.25)),
		).Children(func() {
			ui.Icon(lucide.CircleCheck()).Style(style.FontSize(13), style.TextColor(theme.OkFg), style.NoShrink(true))
			ui.Text(s.tr("已注入纠偏口径", "Steer injected")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.OkFg), style.NoShrink(true))
			if rev.AppliedLabel != "" {
				ui.Text("· " + rev.AppliedLabel).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			} else {
				ui.Spacer()
			}
			iconBtn("ear-done-x-"+rev.ID, s.tr("关闭纠偏提示", "Dismiss"), lucide.X(), iconStyle{
				size: 22, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 12,
			}).OnClick(func() {
				s.DismissEarlySidecarReview(sid)
			})
		})
		return
	}

	var previewAlt *AssumptionAlternative
	affected := map[string]bool{}
	for i := range rev.Alternatives {
		if rev.Alternatives[i].ID == rev.PreviewAltID {
			previewAlt = &rev.Alternatives[i]
			for _, t := range previewAlt.AffectedTitles {
				affected[strings.ToLower(strings.TrimSpace(t))] = true
			}
			break
		}
	}

	ui.Column().Key("ear-card-"+rev.ID).Style(
		style.Width(style.Fill), style.Padding(14, 16), style.Radius(14), style.Gap(10),
		style.Background(theme.SurfaceLowest),
		style.BorderWidth(1), style.BorderColor(accent.Primary.Alpha(0.35)),
	).Children(func() {
		// Header row
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
				ui.Text(s.tr("早期口径抽样 · Sidecar", "Early Sample Review")).Style(
					style.FontSize(11), style.FontWeight(600), style.TextColor(accent.OnContainer), style.SingleLine(true),
				)
			})
			ui.Text(s.tr("非阻塞 · 主任务继续运行中", "Non-blocking · agent keeps running")).Style(
				style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			)
			s.consoleMutedGhostBtn("ear-dismiss-"+rev.ID, s.tr("忽略", "Dismiss"), false, func() {
				s.DismissEarlySidecarReview(sid)
			})
		})

		// Active criteria + question
		if rev.Criteria != "" {
			ui.Text(rev.Criteria).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
		}
		if rev.Question != "" {
			ui.Text(rev.Question).Style(style.FontSize(12), style.TextColor(theme.Ink2))
		}

		// First 3 samples list
		if len(rev.Samples) > 0 {
			ui.Column().Key("ear-samples-"+rev.ID).Style(style.Gap(6)).Children(func() {
				for i, sp := range rev.Samples {
					isAffected := previewAlt != nil && affected[strings.ToLower(strings.TrimSpace(sp.Title))]
					rowBg := theme.SurfaceLow
					rowBd := style.Transparent
					if isAffected {
						rowBg = theme.WaitBg.Alpha(0.65)
						rowBd = theme.WaitFg.Alpha(0.45)
					}
					var badgeTxt string
					var badgeBg, badgeFg style.Color
					switch sp.Status {
					case "included":
						badgeTxt = s.tr("纳入", "Included")
						badgeBg, badgeFg = theme.OkBg, theme.OkFg
					case "borderline":
						badgeTxt = s.tr("待定", "Borderline")
						badgeBg, badgeFg = theme.WaitBg, theme.WaitFg
					case "excluded":
						badgeTxt = s.tr("排除", "Excluded")
						badgeBg, badgeFg = theme.ErrBg, theme.TomatoD
					}
					ui.Row().Key(fmt.Sprintf("ear-sp-%s-%d", rev.ID, i)).Style(
						style.Width(style.Fill), style.Padding(8, 10), style.Radius(10), style.Gap(8), style.Align(style.Start),
						style.Background(rowBg), style.BorderWidth(1), style.BorderColor(rowBd),
					).Children(func() {
						if badgeTxt != "" {
							ui.Box().Style(style.Padding(2, 7), style.Radius(999), style.Background(badgeBg), style.NoShrink(true)).Children(func() {
								ui.Text(badgeTxt).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(badgeFg), style.SingleLine(true))
							})
						}
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
								titleCol := theme.Ink
								titleText := sp.Title
								if isAffected {
									titleCol = theme.Ink3
									titleText = "~~" + sp.Title + "~~"
								}
								ui.Text(titleText).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(titleCol))
								if isAffected {
									ui.Box().Style(style.Padding(1, 6), style.Radius(6), style.Background(theme.ErrBg)).Children(func() {
										ui.Text(s.tr("预计调整/剔除", "Will change")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(theme.TomatoD))
									})
								}
							})
							if sp.Summary != "" {
								ui.Text(sp.Summary).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
							}
							if sp.Reason != "" {
								ui.Text(sp.Reason).Style(style.FontSize(11), style.TextColor(theme.Ink3))
							}
						})
					})
				}
			})
		}

		// Quick refinement alternatives (Preview Impact + Inject Steer)
		if len(rev.Alternatives) > 0 {
			ui.Column().Key("ear-alts-"+rev.ID).Style(style.Gap(6)).Children(func() {
				for _, alt := range rev.Alternatives {
					alt := alt
					previewing := rev.PreviewAltID == alt.ID
					rowBg := theme.SurfaceLow
					rowBd := theme.Line
					if previewing {
						rowBg = accent.Container.Alpha(0.45)
						rowBd = accent.Primary.Alpha(0.55)
					}
					ui.Row().Key("ear-alt-"+rev.ID+"-"+alt.ID).Style(
						style.Width(style.Fill), style.Padding(7, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
						style.Background(rowBg), style.BorderWidth(1), style.BorderColor(rowBd),
					).Children(func() {
						ui.Icon(lucide.SlidersHorizontal()).Style(style.FontSize(12), style.TextColor(accent.Primary), style.NoShrink(true))
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(alt.Label).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink))
							if previewing {
								ui.Text(fmt.Sprintf(s.tr("预览影响（%d 项样本变动）：%s", "Preview (%d affected): %s"), len(alt.AffectedTitles), alt.SteerInstruction)).Style(
									style.FontSize(11), style.TextColor(theme.Ink2),
								)
							}
						})
						prevLbl := s.tr("预览影响", "Preview Impact")
						if previewing {
							prevLbl = s.tr("收起预览", "Hide Preview")
						}
						s.consoleQuietBtn("ear-prev-"+rev.ID+"-"+alt.ID, prevLbl, func() {
							s.PreviewEarlySidecarAlternative(sid, alt.ID)
						})
						s.consolePrimaryBtn("ear-steer-"+rev.ID+"-"+alt.ID, s.tr("注入纠偏", "Inject Steer"), func() {
							s.InjectEarlySidecarSteer(sid, alt.ID)
						})
					})
				}
			})
		}
	})
}
