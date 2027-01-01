package shell

import (
	"fmt"
	"strings"
	"testing"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/modules/oabridge/canvascore"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ==================== Feature #07 — Studio Velvet Canvas Semantic Zoom ====================

func TestWave4CanvasSemanticZoomThresholdsAndCardLock(t *testing.T) {
	// 1. Verify exact Sensecape scale thresholds: Far < 0.48, Mid [0.48, 0.82), Near >= 0.82
	cases := []struct {
		scale  float64
		on     bool
		locked string
		want   canvascore.SemanticDensity
		label  string
	}{
		{0.30, true, "", canvascore.SemanticDensityKeyword, "远景·关键词"},
		{0.47, true, "", canvascore.SemanticDensityKeyword, "远景·关键词"},
		{0.48, true, "", canvascore.SemanticDensitySummary, "中景·结论"},
		{0.65, true, "", canvascore.SemanticDensitySummary, "中景·结论"},
		{0.81, true, "", canvascore.SemanticDensitySummary, "中景·结论"},
		{0.82, true, "", canvascore.SemanticDensityFull, "近景·全文"},
		{1.25, true, "", canvascore.SemanticDensityFull, "近景·全文"},
		// Global semantic zoom disabled -> Near/Full unless card has explicit lock
		{0.25, false, "", canvascore.SemanticDensityFull, "近景·全文"},
		// Per-card lock overrides live zoom scale regardless of zoom tier
		{0.25, true, "full", canvascore.SemanticDensityFull, "近景·全文"},
		{1.40, true, "kw", canvascore.SemanticDensityKeyword, "远景·关键词"},
		{0.35, true, "summary", canvascore.SemanticDensitySummary, "中景·结论"},
	}
	for _, tc := range cases {
		got := canvascore.ResolveSemanticDensity(tc.scale, tc.on, tc.locked)
		if got != tc.want {
			t.Fatalf("ResolveSemanticDensity(scale=%.2f, on=%v, locked=%q) = %q, want %q", tc.scale, tc.on, tc.locked, got, tc.want)
		}
		if lbl := canvascore.SemanticDensityLabel(got); lbl != tc.label {
			t.Fatalf("SemanticDensityLabel(%q) = %q, want %q", got, lbl, tc.label)
		}
	}

	// 2. Verify text projection across Far / Mid / Near tiers
	rawCard := "# 增长引擎架构：多渠道归因\n结论：核心增长来自自然口碑与插件生态。第二句补充细节。\n- 证据 1：留存率提升 18%\n- 证据 2：来源 [Q4 报告]"
	kw := canvascore.ExtractSemanticText(rawCard, canvascore.SemanticDensityKeyword)
	if kw != "增长引擎架构" {
		t.Fatalf("Far keyword projection = %q, want %q", kw, "增长引擎架构")
	}
	sum := canvascore.ExtractSemanticText(rawCard, canvascore.SemanticDensitySummary)
	if !strings.Contains(sum, "增长引擎架构") || !strings.Contains(sum, "核心增长来自自然口碑与插件生态。") || strings.Contains(sum, "证据 1") {
		t.Fatalf("Mid summary projection unexpected: %q", sum)
	}
	full := canvascore.ExtractSemanticText(rawCard, canvascore.SemanticDensityFull)
	if full != rawCard {
		t.Fatalf("Near full projection should return verbatim text")
	}

	// 3. Verify persisted semanticLock / lockedDensity on Velvet Canvas card JSON
	dir := t.TempDir()
	if err := canvascore.Scaffold(dir, "语义缩放画布"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	if err := canvascore.SetCardSemanticLock(dir, "note_tip", canvascore.SemanticDensitySummary); err != nil {
		t.Fatalf("SetCardSemanticLock: %v", err)
	}
	gotLock, err := canvascore.GetCardSemanticLock(dir, "note_tip")
	if err != nil || gotLock != canvascore.SemanticDensitySummary {
		t.Fatalf("GetCardSemanticLock = (%q, %v), want %q", gotLock, err, canvascore.SemanticDensitySummary)
	}
	summaryMap, err := canvascore.Summarize(dir)
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	foundLockInSummary := false
	for _, n := range summaryMap["nodes"].([]map[string]any) {
		if n["id"] == "note_tip" && n["semanticLock"] == "summary" && n["lockedDensity"] == "summary" {
			foundLockInSummary = true
		}
	}
	if !foundLockInSummary {
		t.Fatalf("Summarize did not expose persisted semanticLock on note_tip: %+v", summaryMap["nodes"])
	}

	// Clearing lock works cleanly
	if err := canvascore.SetCardSemanticLock(dir, "note_tip", canvascore.SemanticDensityNone); err != nil {
		t.Fatalf("clear SetCardSemanticLock: %v", err)
	}
	if cleared, _ := canvascore.GetCardSemanticLock(dir, "note_tip"); cleared != canvascore.SemanticDensityNone {
		t.Fatalf("expected cleared semanticLock, got %q", cleared)
	}

	// 4. Verify Velvet Canvas EditorHTML contains Semantic Zoom HUD & projection hooks
	html := canvascore.EditorHTML()
	for _, tok := range []string{"语义缩放", "远景·关键词", "中景·结论", "近景·全文", "锁定当前密度", "__AL_SEM_PROJECT", "__AL_SEM_SYNC"} {
		if !strings.Contains(html, tok) {
			t.Errorf("canvascore.EditorHTML() missing Semantic Zoom token %q", tok)
		}
	}
}

// ==================== Feature #08 — Best Take Multi-Version Assembly + Paragraph Lock ====================

func TestWave4BestTakeAssemblyAndLockedParagraphRewriteGuard(t *testing.T) {
	// 1. Verify ApplyRewriteRespectingLocks protects locked blocks byte-identically
	orig := "<!-- al:lock -->\n## 1. 摘要\n定稿摘要：核心指标达成 120%。\n\n## 2. 执行计划\n初版计划内容。\n"
	rewritten := "## 1. 摘要\nAI 试图改写定稿摘要。\n\n## 2. 执行计划\n润色后的详细 Q2 执行计划。\n"
	merged, skipped, titles := ApplyRewriteRespectingLocks(orig, rewritten)
	if skipped != 1 || len(titles) != 1 || titles[0] != "1. 摘要" {
		t.Fatalf("expected 1 skipped locked section, got skipped=%d titles=%v", skipped, titles)
	}
	if !strings.Contains(merged, "<!-- al:lock -->\n## 1. 摘要\n定稿摘要：核心指标达成 120%。") {
		t.Fatalf("locked section altered:\n%s", merged)
	}
	if !strings.Contains(merged, "润色后的详细 Q2 执行计划。") {
		t.Fatalf("unlocked section not updated:\n%s", merged)
	}

	// 2. End-to-end Best Take assembly via headless ui.Tester on a 3-version Markdown artifact
	e := viewerEnv(t)
	s := e.s

	v1 := "## 1. 背景\n背景来自 v1（最清晰）。\n\n## 2. 方案\n方案 v1 草稿。\n\n## 3. 风险\n风险 v1 简述。\n"
	v2 := "## 1. 背景\n背景 v2 冗长版。\n\n## 2. 方案\n方案来自 v2（架构最优）。\n\n## 3. 风险\n风险 v2 草稿。\n"
	v3 := "## 1. 背景\n背景 v3 偏题版。\n\n## 2. 方案\n方案 v3 缩水版。\n\n## 3. 风险\n风险来自 v3（最完备）。\n"

	a, err := s.artifactSvc.Create(artifact.CreateInput{
		Title:     "proposal.md",
		Kind:      "markdown",
		SessionID: s.activeSessID(),
		Content:   []byte(v1),
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err = s.artifactSvc.Update(artifact.UpdateInput{ArtifactID: a.ID, ExpectedRevisionID: a.HeadRevisionID, Content: []byte(v2), Author: "assistant"})
	if err != nil {
		t.Fatal(err)
	}
	a, err = s.artifactSvc.Update(artifact.UpdateInput{ArtifactID: a.ID, ExpectedRevisionID: a.HeadRevisionID, Content: []byte(v3), Author: "assistant"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.artifacts().Open(OpenArtifactIntent{ArtifactID: a.ID}); err != nil {
		t.Fatal(err)
	}

	v := viewerTester(s)
	settle(v)

	// Open Best Take panel via the mounted button in artifact_viewer.go
	viewerClick(t, v, s.tr("拼装 / 定稿锁", "Best Take / Lock"))
	if !bestTakeExt(s).open[a.ID] {
		t.Fatalf("expected Best Take panel to open")
	}

	// Pick v1 for Section 1, lock Section 1 (and verify switching to v3 is blocked while locked!),
	// pick v2 for Section 2, keep v3 for Section 3.
	viewerClick(t, v, "段落 1 选择 v1")
	viewerClick(t, v, "段落 1 定稿锁")
	viewerClick(t, v, "段落 1 选择 v3") // must be ignored because Section 1 is locked!
	viewerClick(t, v, "段落 2 选择 v2")

	asm := bestTakeExt(s).assemblers[a.ID]
	if asm == nil || asm.Slots[0].SelectedVersion != 1 || !asm.Slots[0].Locked || asm.Slots[1].SelectedVersion != 2 || asm.Slots[2].SelectedVersion != 3 {
		t.Fatalf("unexpected Best Take selections: %+v", asm)
	}

	// Commit assembled version -> creates v4 in artifact.Service
	viewerClick(t, v, s.tr("合成为新版本", "Assemble New Version"))

	revs, err := s.artifactSvc.Versions(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != 4 {
		t.Fatalf("expected 4 revisions after Best Take commit, got %d", len(revs))
	}
	latestRaw, err := s.artifactSvc.ReadContent(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	latest := string(latestRaw)
	for _, must := range []string{
		"<!-- al:lock -->\n## 1. 背景\n背景来自 v1（最清晰）。",
		"方案来自 v2（架构最优）。",
		"风险来自 v3（最完备）。",
	} {
		if !strings.Contains(latest, must) {
			t.Fatalf("assembled v4 missing %q:\n%s", must, latest)
		}
	}
}

func TestWave4BestTakeCJKDuplicateHeadingsDirtyGuardAndDeletedOptIn(t *testing.T) {
	// 1. CJK headings ("2026 计划" vs "2026 总结") AND duplicate "## Notes" under two chapters
	//    must produce distinct slot keys and never drop sections.
	v1 := strings.Join([]string{
		"# 第一章",
		"## 2026 计划",
		"计划 v1",
		"",
		"## 2026 总结",
		"总结 v1",
		"",
		"## Notes",
		"第一章 Notes v1",
		"",
		"# 第二章",
		"## Notes",
		"第二章 Notes v1",
		"",
	}, "\n")
	v2 := strings.Join([]string{
		"# 第一章",
		"## 2026 计划",
		"计划 v2",
		"",
		"## 2026 总结",
		"总结 v2",
		"",
		"## Notes",
		"第一章 Notes v2",
		"",
		"# 第二章",
		"## Notes",
		"第二章 Notes v2",
		"",
	}, "\n")

	asm := NewBestTakeAssembler("art-cjk", []BestTakeVersion{
		{RevisionID: "r1", Number: 1, Markdown: v1},
		{RevisionID: "r2", Number: 2, Markdown: v2},
	})
	if len(asm.Slots) != 6 {
		t.Fatalf("expected 6 distinct slots (2 chapters + 2 CJK sections + 2 Notes), got %d: %+v", len(asm.Slots), asm.Slots)
	}
	slotIdxByKey := map[string]int{}
	for i, sl := range asm.Slots {
		slotIdxByKey[sl.Key] = i
	}
	for _, wantKey := range []string{"sec:第一章/2026-计划", "sec:第一章/2026-总结", "sec:第一章/notes", "sec:第二章/notes"} {
		if _, ok := slotIdxByKey[wantKey]; !ok {
			t.Fatalf("missing distinct slot key %q in %+v", wantKey, slotIdxByKey)
		}
	}
	// Pick v1 for 2026 计划 and 第一章/Notes, keep v2 for 2026 总结 and 第二章/Notes.
	asm.PickVersion(slotIdxByKey["sec:第一章/2026-计划"], 1)
	asm.PickVersion(slotIdxByKey["sec:第一章/notes"], 1)
	out := asm.AssembleMarkdown()
	for _, must := range []string{"计划 v1", "总结 v2", "第一章 Notes v1", "第二章 Notes v2"} {
		if !strings.Contains(out, must) {
			t.Fatalf("assembled CJK/duplicate-heading doc missing %q:\n%s", must, out)
		}
	}

	// 2. Deleted sections from older revisions MUST be ExcludedByDefault=true (never silently resurrected),
	//    and only included when explicitly opted in via ToggleInclude / UI button.
	e := viewerEnv(t)
	s := e.s
	delV1 := "## 保留段落\n保留 v1\n\n## 已删旧段落\n旧版废弃内容，不应自动复活。\n\n## 结论\n结论 v1\n"
	delV2 := "## 保留段落\n保留 v2\n\n## 结论\n结论 v2\n"
	a, err := s.artifactSvc.Create(artifact.CreateInput{
		Title:     "best-take-guards.md",
		Kind:      "markdown",
		SessionID: s.activeSessID(),
		Content:   []byte(delV1),
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err = s.artifactSvc.Update(artifact.UpdateInput{
		ArtifactID:         a.ID,
		ExpectedRevisionID: a.HeadRevisionID,
		Content:            []byte(delV2),
		Author:             "user",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.artifacts().Open(OpenArtifactIntent{ArtifactID: a.ID}); err != nil {
		t.Fatal(err)
	}

	v := viewerTester(s)
	settle(v)
	viewerClick(t, v, s.tr("拼装 / 定稿锁", "Best Take / Lock"))

	delAsm := bestTakeExt(s).assemblers[a.ID]
	if delAsm == nil || len(delAsm.Slots) != 3 {
		t.Fatalf("expected 3 slots (2 latest + 1 deleted older), got %+v", delAsm)
	}
	deletedSlot := delAsm.Slots[2]
	if !deletedSlot.ExcludedByDefault || deletedSlot.Included || deletedSlot.Title != "已删旧段落" {
		t.Fatalf("expected deleted older section to be ExcludedByDefault=true & Included=false, got %+v", deletedSlot)
	}
	defaultMD := delAsm.AssembleMarkdown()
	if strings.Contains(defaultMD, "旧版废弃内容") {
		t.Fatalf("deleted section was silently resurrected in default AssembleMarkdown:\n%s", defaultMD)
	}

	// 3. Dirty-editor & conflict guards MUST block AssembleBestTakeRevision AND UI commit!
	d := s.artifacts().board.doc
	d.live.buffer.Set("本地未保存草稿，绝对不能被 Best Take 静默丢弃！")
	if !d.dirty() {
		t.Fatalf("expected d.dirty() == true after modifying live buffer")
	}
	if _, gerr := AssembleBestTakeRevision(s, d, delAsm); gerr == nil {
		t.Fatalf("expected AssembleBestTakeRevision to fail when d.dirty() == true")
	}
	// Trigger UI refresh and verify clicking disabled commit button does NOT create a new revision or discard draft.
	s.invalidateArtifactHost(d.host)
	settle(v)
	revsBefore, _ := s.artifactSvc.Versions(a.ID)
	_ = v.Click(s.tr("合成为新版本", "Assemble New Version"))
	settle(v)
	revsAfterDirty, _ := s.artifactSvc.Versions(a.ID)
	if len(revsAfterDirty) != len(revsBefore) {
		t.Fatalf("dirty editor commit should be blocked, revs changed %d -> %d", len(revsBefore), len(revsAfterDirty))
	}
	if !strings.Contains(d.live.buffer.String(), "本地未保存草稿") {
		t.Fatalf("unsaved draft was discarded!")
	}

	// Conflict guard check too.
	d.live.buffer.Set(string(d.live.raw))
	d.live.buffer.MarkSaved()
	d.conflict = d.live
	if _, cerr := AssembleBestTakeRevision(s, d, delAsm); cerr == nil {
		t.Fatalf("expected AssembleBestTakeRevision to fail when d.conflict != nil")
	}
	d.conflict = nil
	s.invalidateArtifactHost(d.host)
	settle(v)

	// 4. Commit without opting in deleted section -> v3 MUST NOT contain deleted section.
	viewerClick(t, v, s.tr("合成为新版本", "Assemble New Version"))
	v3Raw, _ := s.artifactSvc.ReadContent(a.ID)
	if strings.Contains(string(v3Raw), "旧版废弃内容") {
		t.Fatalf("default Best Take commit resurrected deleted section:\n%s", string(v3Raw))
	}

	// 5. Re-open Best Take, explicitly opt in the deleted section via UI toggle button, and commit -> v4 includes it!
	viewerClick(t, v, s.tr("拼装 / 定稿锁", "Best Take / Lock"))
	viewerClick(t, v, "段落 3 恢复历史段")
	viewerClick(t, v, s.tr("合成为新版本", "Assemble New Version"))
	v4Raw, _ := s.artifactSvc.ReadContent(a.ID)
	if !strings.Contains(string(v4Raw), "旧版废弃内容，不应自动复活。") {
		t.Fatalf("expected opted-in deleted section to appear in v4:\n%s", string(v4Raw))
	}
}

// ==================== Feature #10 — Single-Axis Dual-Handle Version Timeline Diff ====================

func TestWave4SingleAxisDualHandleTimelineDiff(t *testing.T) {
	// 1. Unit test ComputeTimelineLineDiff
	diff := ComputeTimelineLineDiff("alpha\nbeta\ngamma\n", "alpha\nbeta-updated\ngamma\ndelta\n")
	kinds := map[string]int{}
	for _, ln := range diff {
		kinds[ln.Kind]++
	}
	if kinds["same"] != 2 || kinds["del"] != 1 || kinds["add"] != 2 {
		t.Fatalf("unexpected timeline line diff counts %+v lines=%+v", kinds, diff)
	}

	// 2. Headless ui.Tester verification: 1-handle -> 2-handle diff -> collapse back to 1-handle
	e := viewerEnv(t)
	s := e.s
	a, err := s.artifactSvc.Create(artifact.CreateInput{
		Title:     "release-notes.md",
		Kind:      "markdown",
		SessionID: s.activeSessID(),
		Content:   []byte("# Release\n- Initial launch\n- Basic sync\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err = s.artifactSvc.Update(artifact.UpdateInput{
		ArtifactID:         a.ID,
		ExpectedRevisionID: a.HeadRevisionID,
		Content:            []byte("# Release\n- Initial launch\n- Fast delta sync\n- Semantic Zoom\n"),
		Author:             "user",
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err = s.artifactSvc.Update(artifact.UpdateInput{
		ArtifactID:         a.ID,
		ExpectedRevisionID: a.HeadRevisionID,
		Content:            []byte("# Release\n- Initial launch\n- Fast delta sync\n- Semantic Zoom\n- Record & Replay\n"),
		Author:             "user",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.artifacts().Open(OpenArtifactIntent{ArtifactID: a.ID}); err != nil {
		t.Fatal(err)
	}

	v := viewerTester(s)
	settle(v)

	tl := timelineDiffExt(s).forDoc(a.ID)
	if tl.compareMode {
		t.Fatalf("expected timeline to start in single-handle mode")
	}

	// Single-handle node click switches preview to v1
	viewerClick(t, v, "时间轴 v1")
	d := s.artifacts().board.doc
	if d.current().rev.Number != 1 {
		t.Fatalf("expected single-handle click to switch preview to v1, got v%d", d.current().rev.Number)
	}

	// Toggle into dual-handle comparison mode
	viewerClick(t, v, s.tr("双点对比", "Compare A↔B"))
	if !tl.compareMode || tl.leftIdx != 0 || tl.rightIdx != 1 {
		t.Fatalf("expected dual-handle compareMode=true (0 vs 1), got compare=%v left=%d right=%d", tl.compareMode, tl.leftIdx, tl.rightIdx)
	}

	// Move handle B to v3 and confirm side-by-side diff renders additions & deletions
	viewerClick(t, v, "时间轴 v3")
	if !tl.compareMode || tl.leftIdx != 0 || tl.rightIdx != 2 {
		t.Fatalf("expected handle B moved to v3 (0 vs 2), got left=%d right=%d", tl.leftIdx, tl.rightIdx)
	}
	allTexts := strings.Join(v.Texts(), " ")
	if !strings.Contains(allTexts, "Basic sync") || !strings.Contains(allTexts, "Record & Replay") {
		t.Fatalf("expected side-by-side diff to display deleted 'Basic sync' and added 'Record & Replay', got: %s", allTexts)
	}

	// Collapse smoothly back to single-version view via "叠回单点"
	viewerClick(t, v, s.tr("叠回单点", "Single View"))
	if tl.compareMode {
		t.Fatalf("expected timeline to collapse back to single-handle mode")
	}
	if d.current().rev.Number != 3 {
		t.Fatalf("expected collapsed single view to show v3, got v%d", d.current().rev.Number)
	}

	// Re-enter dual-handle mode and verify picking the same node for both handles also collapses back to single mode
	viewerClick(t, v, s.tr("双点对比", "Compare A↔B"))
	if !tl.compareMode {
		t.Fatalf("expected dual-handle mode active")
	}
	// Active slot is B (rightIdx=2), leftIdx=1 (v2); clicking v2 makes left==right -> collapses!
	viewerClick(t, v, "时间轴 v2")
	if tl.compareMode {
		t.Fatalf("expected matching left==right node click to collapse back to single-handle mode")
	}
}

// ==================== Feature #09B — Explicit Record & Replay + Post-Hoc Capture ====================

func TestWave4RecordReplayPostHocCaptureDryRunAndSkillStoreSave(t *testing.T) {
	e := newEnv(t)
	s := e.s
	s.skStore = sysmgr.NewSkillStore(t.TempDir())

	// 1. Feed 22 steps into the rolling capture ring (including a sensitive password step!)
	// to verify rolling cap = 20 AND automatic redaction of sensitive steps.
	for i := 1; i <= 18; i++ {
		s.RecordSkillStep(RecordedStep{
			Kind:           "control_click",
			App:            "ERP",
			Window:         "导航页",
			ControlLabel:   fmt.Sprintf("菜单 %d", i),
			SemanticIntent: "切换工作模块",
		})
	}
	// Sensitive password step — MUST be rejected and NEVER persisted!
	ok := s.RecordSkillStep(RecordedStep{
		Kind:         "control_input",
		App:          "ERP",
		Window:       "登录弹窗",
		ControlLabel: "管理员密码",
		RawValue:     "SuperSecretPassword123!",
		Sensitive:    true,
	})
	if ok {
		t.Fatalf("expected sensitive password step to be rejected")
	}
	// Also test heuristic password detection even when Sensitive flag was false
	if s.RecordSkillStep(RecordedStep{
		Kind:         "control_input",
		App:          "ERP",
		Window:       "鉴权",
		ControlLabel: "API Token",
		RawValue:     "sk-live-secret-token-999",
	}) {
		t.Fatalf("expected heuristic token step to be rejected")
	}

	// Add the 4 actual workflow steps the user performed without clicking Record first
	workflowSteps := []RecordedStep{
		{Kind: "app_focus", App: "ERP", Window: "采购月报中心"},
		{Kind: "control_input", App: "ERP", Window: "采购月报中心", ControlLabel: "月份筛选", RawValue: "2026-12"},
		{Kind: "control_input", App: "ERP", Window: "采购月报中心", ControlLabel: "截止日期", RawValue: "2027-01-08"},
		{Kind: "control_input", App: "ERP", Window: "采购月报中心", ControlLabel: "目标团队", RawValue: "华东采购组"},
		{Kind: "file_export", App: "ERP", Window: "采购月报中心", ControlLabel: "导出报表", RawValue: "/Users/lu/exports/procurement-2026-12.xlsx"},
	}
	for _, st := range workflowSteps {
		if !s.RecordSkillStep(st) {
			t.Fatalf("expected non-sensitive step to be recorded: %+v", st)
		}
	}

	rec := recordReplayExt(s).recorder
	if rec.RingLen() != skillCaptureRingMax {
		t.Fatalf("expected rolling capture ring capped at %d, got %d", skillCaptureRingMax, rec.RingLen())
	}
	if rec.RedactedCount() != 2 {
		t.Fatalf("expected 2 redacted sensitive steps, got %d", rec.RedactedCount())
	}

	// 2. Post-hoc capture last 5 steps (Ableton Capture style) -> synthesize SKILL.md
	draft := s.CaptureRecentSkillSteps(5, "review-monthly-report", "按用户指定月份导出采购月报并核对结果。")
	if strings.Contains(draft.Markdown, "SuperSecretPassword123!") || strings.Contains(draft.Markdown, "sk-live-secret") {
		t.Fatalf("SKILL.md leaked sensitive credentials:\n%s", draft.Markdown)
	}
	for _, req := range []string{
		"name: review-monthly-report",
		"## 所需输入",
		"## 操作",
		"## 验收",
		"{{month}}",
		"{{date}}",
		"{{output_path}}",
		"{{target}}",
		"等待本机用户确认",
		"缺少证据时报告未核验",
	} {
		if !strings.Contains(draft.Markdown, req) {
			t.Fatalf("synthesized SKILL.md missing %q:\n%s", req, draft.Markdown)
		}
	}

	// 3. Dry-Run Parameterized Replay with swapped variable values
	plan := DryRunReplaySkill(draft, map[string]string{
		"month":       "2027-02",
		"date":        "2027-02-28",
		"target":      "华南采购组",
		"output_path": "/Users/lu/exports/procurement-2027-02.xlsx",
	})
	if !plan.Ready || len(plan.MissingParams) != 0 {
		t.Fatalf("expected Ready dry-run plan, got %+v", plan)
	}
	joinedPlan := ""
	hasConfirmGuard := false
	for _, st := range plan.Steps {
		joinedPlan += st.RenderedAction + "\n"
		if st.RequiresConfirm && st.GuardWarning != "" {
			hasConfirmGuard = true
		}
	}
	for _, expected := range []string{"2027-02", "2027-02-28", "华南采购组", "/Users/lu/exports/procurement-2027-02.xlsx"} {
		if !strings.Contains(joinedPlan, expected) {
			t.Fatalf("dry-run replay did not substitute %q:\n%s", expected, joinedPlan)
		}
	}
	if !hasConfirmGuard {
		t.Fatalf("expected file_export step to carry safety confirmation guard in dry-run plan: %+v", plan.Steps)
	}

	// Dry-run with missing param reports MissingParams & Ready=false
	incompletePlan := DryRunReplaySkill(draft, map[string]string{"month": "2027-02"})
	if incompletePlan.Ready || len(incompletePlan.MissingParams) == 0 {
		t.Fatalf("expected incomplete dry-run to flag missing params, got %+v", incompletePlan)
	}

	// 4. Explicit Recording Session (Start -> steps + sensitive -> Stop)
	s.StartSkillRecording("weekly-sync")
	s.RecordSkillStep(RecordedStep{Kind: "app_focus", App: "Notes", Window: "周报"})
	s.RecordSkillStep(RecordedStep{Kind: "control_input", App: "Notes", Window: "周报", ControlLabel: "密码", RawValue: "secret", Sensitive: true})
	s.RecordSkillStep(RecordedStep{Kind: "control_input", App: "Notes", Window: "周报", ControlLabel: "周期", RawValue: "2027-03"})
	explicitDraft := s.StopSkillRecording("weekly-sync", "整理指定月份周报")
	if len(explicitDraft.Steps) != 2 || !strings.Contains(explicitDraft.Markdown, "{{month}}") {
		t.Fatalf("unexpected explicit recorded draft: %+v", explicitDraft)
	}

	// 5. Headless ui.Tester test: open "录制技能" modal from Skills view, capture, dry-run, and save to s.skStore!
	v := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			s.consoleModalRoot("skills-test", ui.Column().Style(modalHostStyle(), style.Width(style.Fill), style.Height(style.Fill)), func() {
				s.consoleSkillsView()
			})
		})
	}, 780, 680)
	settle(v)

	viewerClick(t, v, s.tr("录制技能", "Record Skill"))
	if !recordReplayExt(s).modalOpen {
		t.Fatalf("expected Record Skill modal to open")
	}
	// Trigger post-hoc capture from the modal
	viewerClick(t, v, fmt.Sprintf(s.tr("捕捉刚才 %d 步", "Capture Last %d Steps"), 5))
	// Trigger Dry-Run Preview
	viewerClick(t, v, s.tr("预演回放 (Dry-Run)", "Dry-Run Preview"))
	if recordReplayExt(s).lastPlan == nil || !recordReplayExt(s).lastPlan.Ready {
		t.Fatalf("expected dry-run plan to populate from modal: %+v", recordReplayExt(s).lastPlan)
	}
	// Save directly into s.skStore
	viewerClick(t, v, s.tr("保存到技能库", "Save to Skills"))

	savedID := recordReplayExt(s).draft.ID
	sk, found := s.skStore.Read(savedID, nil)
	if !found {
		t.Fatalf("expected recorded skill %q to be saved in SkillStore", savedID)
	}
	if !strings.Contains(sk.Content, "## 所需输入") || !strings.Contains(sk.Content, "## 操作") || !strings.Contains(sk.Content, "## 验收") {
		t.Fatalf("saved SKILL.md content invalid:\n%s", sk.Content)
	}
}

func TestWave4_LiveToolEndFeedsSkillCaptureRingWithSecretRedaction(t *testing.T) {
	e := newEnv(t)
	s := e.s

	// Simulate real tool executions in a live turn: web_search, write, desktop_act,
	// noisy show_chips (ignored), and a secret-bearing bash command (auto-redacted!).
	s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "web_search", ToolID: "t1", Args: `{"query":"Linear pricing 2027-04"}`})
	s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "web_search", ToolID: "t1", Result: "Pricing found"})

	s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "bash", ToolID: "t-sec", Args: `{"command":"curl -H 'Authorization: Bearer sk-live1234567890abcdef123456' https://api.example.com"}`})
	s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "bash", ToolID: "t-sec", Result: "200 OK"})

	s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "show_chips", ToolID: "t-ui", Args: `{"chips":["ok"]}`})
	s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "show_chips", ToolID: "t-ui", Result: "ok"})

	s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "desktop_act", ToolID: "t2", Args: `{"app":"Notes","action":"type_text","ref":"body","text":"2027-04 月度汇总"}`})
	s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "desktop_act", ToolID: "t2", Result: "verified"})

	s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "write", ToolID: "t3", Args: `{"path":"/tmp/monthly-report-2027-04.md","content":"# ok"}`})
	s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "write", ToolID: "t3", Result: "wrote file"})

	draft := s.CaptureRecentSkillSteps(10, "live-monthly-sync", "自动从真实工具执行流提炼月度同步技能")
	if len(draft.Steps) != 3 {
		t.Fatalf("expected 3 captured semantic steps (dropping secret bash & show_chips), got %d: %+v", len(draft.Steps), draft.Steps)
	}
	if strings.Contains(draft.Markdown, "sk-live1234567890abcdef123456") {
		t.Fatalf("secret leaked into synthesized SKILL.md:\n%s", draft.Markdown)
	}
	if !strings.Contains(draft.Markdown, "{{month}}") || !strings.Contains(draft.Markdown, "{{output_path}}") {
		t.Fatalf("expected parameterized placeholders in synthesized SKILL.md:\n%s", draft.Markdown)
	}
}
