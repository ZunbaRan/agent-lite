package shell

import (
	"bytes"
	"context"
	"encoding/base64"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/theme"
)

func clickPoint(v *ui.Tester, pt ui.Point) {
	v.PressButton(pt, 0, 1)
	v.ReleaseButton(pt, 0)
	settle(v)
}

// ============================================================================
// Feature #04 — Draggable / Attachable Prompt Lenses
// ============================================================================

func TestWave3AILensInspectionCacheNonDestructiveAndAdopt(t *testing.T) {
	s := viewerEnv(t).s

	// 1. Built-in 4 lenses + user custom lens.
	lenses := s.AILenses()
	if len(lenses) < 4 {
		t.Fatalf("expected 4 built-in lenses, got %d", len(lenses))
	}
	custom := s.AddCustomLens("查合规", "检查是否遗漏 GDPR 与隐私合规告知")
	if !custom.Custom || !strings.Contains(custom.Label, "查合规") {
		t.Fatalf("unexpected custom lens: %+v", custom)
	}
	if _, ok := s.FindAILens(custom.ID); !ok {
		t.Fatalf("custom lens %q not registered", custom.ID)
	}

	// 2. LLM-backed inspection + cache hit on repeat + cache invalidation on edit.
	var llmCalls atomic.Int32
	s.wikiLLM = func(_ context.Context, _, user string, _ int) (string, error) {
		llmCalls.Add(1)
		return "- 反例 1：弱网环境下同步必然延迟。\n- 反例 2：冷启动时无本地缓存。", nil
	}
	counterLens, ok := s.FindAILens("counter")
	if !ok {
		t.Fatal("missing built-in counter lens")
	}
	const para = "本方案必然在 100% 场景下将响应延迟降低 80%，且所有用户都能获得零抖动体验。"
	first := s.InspectParagraphWithLens(context.Background(), "doc:prd", 0, para, counterLens)
	if first.FromCache || !first.UsedLLM || llmCalls.Load() != 1 || len(first.Bullets) < 2 {
		t.Fatalf("expected fresh LLM inspection, got %+v (calls=%d)", first, llmCalls.Load())
	}
	second := s.InspectParagraphWithLens(context.Background(), "doc:prd", 0, para, counterLens)
	if !second.FromCache || llmCalls.Load() != 1 || second.Analysis != first.Analysis {
		t.Fatalf("expected instant cache hit without second LLM call, got %+v (calls=%d)", second, llmCalls.Load())
	}
	// Editing the paragraph changes textHash and bypasses stale cache.
	third := s.InspectParagraphWithLens(context.Background(), "doc:prd", 0, para+"（修订）", counterLens)
	if third.FromCache || llmCalls.Load() != 2 {
		t.Fatalf("expected cache miss on edited text, got %+v (calls=%d)", third, llmCalls.Load())
	}

	// 3. Offline heuristic fallback (wikiLLM == nil) never errors and produces meaningful output.
	s.wikiLLM = nil
	for _, id := range []string{"counter", "source", "plain", "risk", custom.ID} {
		lens, ok := s.FindAILens(id)
		if !ok {
			t.Fatalf("missing lens %q", id)
		}
		res := s.InspectParagraphWithLens(context.Background(), "doc:offline", 1, para, lens)
		if res.UsedLLM || strings.TrimSpace(res.Analysis) == "" || len(res.Bullets) == 0 {
			t.Fatalf("offline fallback failed for %s: %+v", id, res)
		}
	}

	// 4. Headless UI test in Markdown Artifact Viewer: non-destructive hover/click + dismiss + adopt as ComposerComment.
	const origMD = "# 架构提案\n\n本方案必然在 100% 场景下把首屏渲染压到 20ms 以内。\n\n后续所有模块将默认关闭回滚开关。\n"
	d := viewerOpen(t, s, "proposal.md", []byte(origMD))
	v := inlineViewer(s, d.host)

	// Arm 「🔍 找反例」 lens via UI pill.
	viewerClick(t, v, "🔍 找反例")
	if s.ArmedAILensID() != "counter" {
		t.Fatalf("expected counter lens armed, got %q", s.ArmedAILensID())
	}
	// Click first prose paragraph to show non-destructive dashed overlay.
	viewerClick(t, v, "本方案必然在 100% 场景下把首屏渲染压到 20ms 以内。")
	if !v.HasText("采纳为正式批注") || !v.HasText("收起镜片") {
		t.Fatalf("expected lens overlay actions in viewer, got: %v", v.Texts())
	}
	// Verify strictly non-destructive: original buffer untouched and 0 composer comments created.
	if d.live.buffer.String() != origMD {
		t.Fatalf("lens inspection mutated original document prose")
	}
	if s.hasComposerComments() {
		t.Fatalf("lens preview must not create ComposerComment before user adopts")
	}

	// Dismissing the lens restores untouched state with 0 comments.
	viewerClick(t, v, "收起镜片")
	if _, active := s.ActiveLensInspection("artifact:" + d.meta.ID); active {
		t.Fatal("expected lens overlay dismissed after clicking 收起镜片")
	}
	if s.hasComposerComments() {
		t.Fatal("dismissing lens must leave 0 composer comments")
	}

	// Re-inspect with 「⚠️ 挑漏洞」 and explicitly adopt as formal ComposerComment.
	viewerClick(t, v, "⚠️ 挑漏洞")
	viewerClick(t, v, "后续所有模块将默认关闭回滚开关。")
	if !v.HasText("采纳为正式批注") {
		t.Fatalf("expected risk lens overlay, got: %v", v.Texts())
	}
	viewerClick(t, v, "采纳为正式批注")
	comments := s.composerComments()
	if len(comments) != 1 {
		t.Fatalf("expected exactly 1 adopted ComposerComment, got %d", len(comments))
	}
	c := comments[0]
	if !strings.Contains(c.Location, "挑漏洞") || !strings.Contains(c.SelectedText, "关闭回滚开关") || !strings.Contains(c.Comment, "挑漏洞") {
		t.Fatalf("unexpected adopted comment payload: %+v", c)
	}
	if d.live.buffer.String() != origMD {
		t.Fatal("adopting lens as comment must still keep source prose non-destructively untouched")
	}

	// 5. Verify Readex workspace mounts the AI Lens strip cleanly too.
	e, ct, ws, _ := openReadexUXWorkspace(t)
	if !ct.HasText("🔍 找反例") || !ct.HasText("📎 查出处") || !ct.HasText("💬 大白话") || !ct.HasText("⚠️ 挑漏洞") {
		t.Fatalf("expected all 4 AI Lens pills in Readex top bar, got: %v", ct.Texts())
	}
	mustClick(t, ct, "🔍 找反例")
	if e.s.ArmedAILensID() != "counter" {
		t.Fatalf("expected Readex lens armed, got %q (ws=%s)", e.s.ArmedAILensID(), ws.ID)
	}
}

// ============================================================================
// Feature #11 — Multi-Option Synchronized Key-Block Loupe
// ============================================================================

func TestWave3KeyBlockLoupeExtractsTrapsAndSwitchesFocusUI(t *testing.T) {
	docs := []ComparisonDoc{
		{
			ID:    "quote-a",
			Title: "供应商 A（稳健版）",
			Content: "总价：¥120,000（含税 6% 增值税专用发票）。\n" +
				"付款账期：签约预付 30%，终验合格后 Net 30 支付尾款。\n" +
				"违约与责任：双方违约责任上限为合同总额 100%。\n" +
				"交付范围：包含 iOS/Android/Web 全平台代码、交付源码与上线部署。\n",
		},
		{
			ID:    "quote-b",
			Title: "供应商 B（低价陷阱版）",
			Content: "报价总价：¥108,000（不含税，另计 6% 增值税）。\n" +
				"付款条件：签约即需预付 80%，验收前付清全款。\n" +
				"责任免除：乙方不承担间接损失，赔偿上限不超过 15%。\n" +
				"交付范围：仅含 Web 端基础版本，不含源码与部署运维。\n",
		},
		{
			ID:    "quote-c",
			Title: "供应商 C（高溢价单方版）",
			Content: "项目总价：¥175,000（含税）。\n" +
				"付款账期：首付 20%，交付里程碑 2026-06-30，验收后 T+30 结算。\n" +
				"违约条款：乙方保留单方解除权与最终解释权。\n" +
				"交付范围：含 Web 与桌面端，交付源码与培训。\n",
		},
	}

	loupe := ExtractKeyComparisonBlocks(docs)
	if len(loupe.Docs) != 3 || len(loupe.Fields) != 4 {
		t.Fatalf("unexpected loupe dimensions: docs=%d fields=%d", len(loupe.Docs), len(loupe.Fields))
	}

	// Price axis: Quote B flagged for tax-exclusive trap, Quote C flagged for price outlier, Quote A clean.
	priceBlocks := loupe.Blocks[CompareFieldPrice]
	if priceBlocks[0].Warning {
		t.Fatalf("Quote A tax-inclusive fair price should not warn: %+v", priceBlocks[0])
	}
	if !priceBlocks[1].Warning || !strings.Contains(priceBlocks[1].WarningReason, "不含税") {
		t.Fatalf("expected Quote B flagged for tax-exclusive trap, got %+v", priceBlocks[1])
	}
	if !priceBlocks[2].Warning || !strings.Contains(priceBlocks[2].WarningReason, "偏高") {
		t.Fatalf("expected Quote C flagged as high-price outlier, got %+v", priceBlocks[2])
	}

	// Term axis: Quote B flagged for 80% high prepayment.
	termBlocks := loupe.Blocks[CompareFieldTerm]
	if !termBlocks[1].Warning || !strings.Contains(termBlocks[1].WarningReason, "高预付") {
		t.Fatalf("expected Quote B flagged for high prepayment trap, got %+v", termBlocks[1])
	}
	if termBlocks[0].Warning {
		t.Fatalf("Quote A standard 30%% + Net 30 should not warn: %+v", termBlocks[0])
	}

	// Liability axis: Quote B indirect-loss exclusion & Quote C unilateral termination flagged.
	liabBlocks := loupe.Blocks[CompareFieldLiability]
	if !liabBlocks[1].Warning || !liabBlocks[2].Warning {
		t.Fatalf("expected liability warnings on Quote B and C, got B=%+v C=%+v", liabBlocks[1], liabBlocks[2])
	}

	// Scope axis: Quote B flagged for excluding source code.
	scopeBlocks := loupe.Blocks[CompareFieldScope]
	if !scopeBlocks[1].Warning || !strings.Contains(scopeBlocks[1].WarningReason, "范围") {
		t.Fatalf("expected scope exclusion warning on Quote B, got %+v", scopeBlocks[1])
	}

	// Headless UI verification inside Markdown Artifact Viewer with sibling workspace quotes.
	s := viewerEnv(t).s
	dir := s.wbEffectiveWorkDir(s.activeSession())
	for _, doc := range docs {
		if err := os.WriteFile(filepath.Join(dir, doc.ID+".md"), []byte(doc.Content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d := viewerOpen(t, s, "quote-a.md", []byte(docs[0].Content))
	v := inlineViewer(s, d.host)

	viewerClick(t, v, "⚖️ 对比关键块")
	if !v.HasText("同步放大镜") || !v.HasText("不含税") {
		t.Fatalf("expected Key-Block Loupe open with tax-exclusive warning, got: %v", v.Texts())
	}
	// Switch focus to 「付款账期」 and verify synchronized cards switch to high prepayment trap.
	viewerClick(t, v, "付款账期")
	if !v.HasText("高预付风险") {
		t.Fatalf("expected synchronized term cards highlighting high prepayment trap, got: %v", v.Texts())
	}
	// Switch focus to 「违约上限」 and verify unilateral clause warning appears.
	viewerClick(t, v, "违约上限")
	if !v.HasText("单方解除") {
		t.Fatalf("expected synchronized liability cards highlighting unilateral clause, got: %v", v.Texts())
	}
}

// ============================================================================
// Feature #12 — Intra-Document Paragraph Premise Dependency Red/Yellow Lights
// ============================================================================

func TestWave3DocuDebugRedYellowLightsAndSyncResolution(t *testing.T) {
	const oldPRD = `# 产品需求文档

## 一、准入方式
系统要求所有用户必须登录账号体系（OAuth/SSO）后方可使用核心功能。

> 合规引用约束：根据企业安全合规要求，访问个人数据模块必须登录并进行实名账号认证。

## 二、个性化推荐
基于用户登录态与个人历史记录，首页实时生成个性化推荐列表。

## 三、配额与计费
系统按登录后的账号配额统计每月调用次数并结算。
`

	// Upstream edit flips Para 0 from mandatory login -> anonymous guest no-login!
	const newPRD = `# 产品需求文档

## 一、准入方式
系统改为完全免登录匿名游客模式，无需注册即可直接体验全部核心功能。

> 合规引用约束：根据企业安全合规要求，访问个人数据模块必须登录并进行实名账号认证。

## 二、个性化推荐
基于用户登录态与个人历史记录，首页实时生成个性化推荐列表。

## 三、配额与计费
系统按登录后的账号配额统计每月调用次数并结算。
`

	graph := AnalyzeDocDependencies("prd.md", oldPRD, newPRD)
	if len(graph.Paragraphs) != 4 {
		t.Fatalf("expected 4 paragraphs, got %d: %+v", len(graph.Paragraphs), graph.Paragraphs)
	}
	if len(graph.Edges) < 2 {
		t.Fatalf("expected directed premise dependency edges from Para 0, got %+v", graph.Edges)
	}

	// Para 0 contradicts quoted constraint in Para 1 -> RED conflict light!
	l0 := graph.Lights[0]
	if l0 == nil || l0.Status != DocLightRed {
		t.Fatalf("expected RED conflict light on edited Para 0, got %+v", l0)
	}
	// Downstream Para 2 & Para 3 depend on Para 0's 「准入方式」 -> YELLOW stale_premise lights!
	for _, idx := range []int{2, 3} {
		l := graph.Lights[idx]
		if l == nil || l.Status != DocLightYellow || l.UpstreamPara != 0 || l.Concept != "准入方式" {
			t.Fatalf("expected YELLOW stale_premise light on Para %d depending on Para 0, got %+v", idx, l)
		}
		if !strings.Contains(l.Reason, "前提已变") || !strings.Contains(l.Reason, "第 1 段") {
			t.Fatalf("expected clear human-readable reason on Para %d, got %q", idx, l.Reason)
		}
	}

	// Headless UI test in Markdown Artifact Viewer: edit baseline -> render banner + per-para lights -> click Sync to resolve!
	s := viewerEnv(t).s
	d := viewerOpen(t, s, "prd.md", []byte(oldPRD))
	docKey := "artifact:" + d.meta.ID
	s.SetDocDependencyBaseline(docKey, oldPRD, newPRD)
	d.live.buffer.Set(newPRD)

	v := inlineViewer(s, d.host)
	if !v.HasText("DocuDebug") || !v.HasText("约束冲突") || !v.HasText("前提过期") {
		t.Fatalf("expected red & yellow lights banner in Markdown viewer, got: %v", v.Texts())
	}

	// Sync downstream Para 2 and Para 3 via SyncDependentParagraph (verifies rewrite, ComposerComment, and light resolution).
	updated, cmt2, err := s.SyncDependentParagraph(context.Background(), docKey, 2, d.live.buffer.String())
	if err != nil {
		t.Fatalf("SyncDependentParagraph(2) failed: %v", err)
	}
	if !strings.Contains(updated, "免登录/匿名访客") || !strings.Contains(cmt2.Comment, "前提同步") {
		t.Fatalf("expected synced rewrite + comment for Para 2, got updated=%q comment=%+v", updated, cmt2)
	}
	updated, _, err = s.SyncDependentParagraph(context.Background(), docKey, 3, updated)
	if err != nil {
		t.Fatalf("SyncDependentParagraph(3) failed: %v", err)
	}
	// Resolve red conflict light on Para 0 as well.
	updated, _, err = s.SyncDependentParagraph(context.Background(), docKey, 0, updated)
	if err != nil {
		t.Fatalf("SyncDependentParagraph(0) failed: %v", err)
	}
	if _, stillActive := s.activeDocDependencies(docKey); stillActive {
		t.Fatal("expected all dependency lights resolved after syncing flagged paragraphs")
	}
}

// ============================================================================
// Feature #13 — Consensus Evidence Meter + Conflict Auto-Downgrade
// ============================================================================

func TestWave3ConsensusMeterReprintDedupDowngradeAndMarkdownFence(t *testing.T) {
	items := []EvidenceItem{
		{
			Title:       "原发博客：咖啡因显著提升短时记忆",
			Source:      "TechHealth Blog",
			PublishedAt: "2023-04-10",
			Quote:       "在 30 名志愿者测试中，200mg 咖啡因让短时回忆准确率提升 12%。",
			Stance:      "support",
			OriginGroup: "blog-2023-x",
		},
		{
			Title:       "【转载】咖啡因可提升短时记忆",
			Source:      "Mirror Portal A",
			PublishedAt: "2023-04-15",
			Quote:       "据 TechHealth Blog 报道，200mg 咖啡因让短时回忆提升 12%。",
			Stance:      "support",
			OriginGroup: "blog-2023-x",
		},
		{
			Title:       "【二次转载】喝咖啡就能变聪明？",
			Source:      "Digest Daily B",
			PublishedAt: "2023-05-01",
			Quote:       "转述旧文：30 名志愿者测试中短时回忆提升 12%。",
			Stance:      "support",
			OriginGroup: "blog-2023-x",
		},
		{
			Title:       "双盲对照试验：低剂量咖啡因改善警觉性",
			Source:      "Nature Human Behaviour",
			PublishedAt: "2025-01-12",
			Quote:       "100mg 剂量可提高持续注意力，但对复杂推理无显著差异。",
			Stance:      "support",
			OriginGroup: "nature-2025",
		},
		{
			Title:       "大样本 Meta 分析：高剂量无长期记忆增益",
			Source:      "NEJM Review",
			PublishedAt: "2025-06-20",
			Quote:       "综合 42 项研究显示，长期高剂量摄入并不能稳定提升工作记忆。",
			Stance:      "oppose",
			OriginGroup: "nejm-2025",
		},
		{
			Title:       "睡眠剥夺组对照：咖啡因无法弥补睡眠债",
			Source:      "Lancet Neurology",
			PublishedAt: "2026-01-08",
			Quote:       "在睡眠不足条件下，咖啡因组与安慰剂组的决策错误率无统计学差异。",
			Stance:      "oppose",
			OriginGroup: "lancet-2026",
		},
	}

	// 1. Without reprint deduplication: 4 support vs 2 oppose => 67% / 33%.
	rawRep := BuildConsensusReport("咖啡因是否稳定提升人类工作记忆？", items, false, true)
	if rawRep.IndependentCount != 6 || rawRep.SyndicatedSkipped != 0 || rawRep.SupportPct != 67 || rawRep.OpposePct != 33 {
		t.Fatalf("unexpected raw consensus ratio: %+v", rawRep)
	}

	// 2. With reprint deduplication: 2 reprints skipped -> 2 support vs 2 oppose => 50% / 50%!
	dedupRep := BuildConsensusReport("咖啡因是否稳定提升人类工作记忆？", items, true, true)
	if dedupRep.IndependentCount != 4 || dedupRep.SyndicatedSkipped != 2 || dedupRep.SupportPct != 50 || dedupRep.OpposePct != 50 {
		t.Fatalf("reprint deduplication did not rebalance ratio to 50/50: %+v", dedupRep)
	}
	if !dedupRep.HasConflict || !dedupRep.Downgraded || dedupRep.MainProse != dedupRep.SharedFact {
		t.Fatalf("expected conflict auto-downgrade to SharedFact, got %+v", dedupRep)
	}
	if !strings.Contains(dedupRep.ContestedDetails, "2023-04-10") || !strings.Contains(dedupRep.ContestedDetails, "2025-06-20") {
		t.Fatalf("expected primary quotes with dates in ContestedDetails, got %q", dedupRep.ContestedDetails)
	}

	// 3. Disabling conservative downgrade stops downgrading MainProse to SharedFact.
	noDownRep := BuildConsensusReport("咖啡因是否稳定提升人类工作记忆？", items, true, false)
	if noDownRep.Downgraded || noDownRep.MainProse == noDownRep.SharedFact {
		t.Fatalf("expected non-downgraded prose when conservativeDowngrade=false, got %+v", noDownRep)
	}

	// 4. Native ```consensus Markdown block renders interactive Consensus Meter with live toggles!
	const consensusMD = "# 证据核查\n\n```consensus\n" + `{
  "question": "咖啡因是否稳定提升人类工作记忆？",
  "items": [
    {"title": "原发博客", "source": "BlogA", "published_at": "2023-04-10", "quote": "短时回忆提升 12%", "stance": "support", "origin_group": "g1"},
    {"title": "转载 1", "source": "PortalB", "published_at": "2023-04-15", "quote": "转述提升 12%", "stance": "support", "origin_group": "g1"},
    {"title": "转载 2", "source": "PortalC", "published_at": "2023-04-20", "quote": "二次转述 12%", "stance": "support", "origin_group": "g1"},
    {"title": "Nature 2025", "source": "Nature", "published_at": "2025-01-12", "quote": "提高警觉性", "stance": "support", "origin_group": "g2"},
    {"title": "NEJM 2025", "source": "NEJM", "published_at": "2025-06-20", "quote": "无稳定工作记忆增益", "stance": "oppose", "origin_group": "g3"},
    {"title": "Lancet 2026", "source": "Lancet", "published_at": "2026-01-08", "quote": "无法弥补睡眠债", "stance": "oppose", "origin_group": "g4"}
  ]
}` + "\n```\n"

	s := viewerEnv(t).s
	d := viewerOpen(t, s, "evidence.md", []byte(consensusMD))
	v := inlineViewer(s, d.host)

	if !v.HasText("支持 50% (2)") || !v.HasText("反对 50% (2)") || !v.HasText("已剔除 2 条转载") || !v.HasText("正文已退回共同事实") {
		t.Fatalf("expected live Consensus Meter card with deduped 50/50 split & downgrade badge, got: %v", v.Texts())
	}
	// Toggle off 「剔除重复转载源」 and verify live ratio flips to 67% / 33%!
	viewerClick(t, v, "剔除重复转载源")
	if !v.HasText("支持 67% (4)") || !v.HasText("反对 33% (2)") {
		t.Fatalf("expected toggling reprint dedup off to update live ratio to 67%%/33%%, got: %v", v.Texts())
	}
	// Toggle off 「冲突时正文退回共同事实」 and verify downgrade badge disappears.
	viewerClick(t, v, "冲突时正文退回共同事实")
	if v.HasText("正文已退回共同事实") {
		t.Fatalf("expected downgrade badge hidden after toggling conservative downgrade off, got: %v", v.Texts())
	}
}

// ============================================================================
// Feature #14 — Single-Image / WebView Multi-Pin Spatial Anchors in One Batch
// ============================================================================

func TestWave3MultiPinSpatialAnchorsDragAndBatchSubmit(t *testing.T) {
	s, backend, raw := mediaEnv(t)
	hash, err := s.artifactSvc.Blobs.Put(raw)
	if err != nil {
		t.Fatal(err)
	}
	s.ShowConsole("test")
	v := ui.NewTester(s.ConsoleView, 1180, 780)
	s.openLightbox([]agent.MessagePart{{Kind: "image", Name: "poster.png", MIME: "image/png", AssetID: hash}}, 0)
	l := s.lightbox.Peek()
	mediaWait(t, s, func() bool { return l.bitmap.Peek() != nil })
	settle(v)

	viewerClick(t, v, s.tr("标注与编辑", "Annotate & Edit"))
	viewerClick(t, v, s.tr("多点锚定", "Pin"))
	if l.tool.Peek() != "pin" {
		t.Fatalf("expected pin tool active, got %q", l.tool.Peek())
	}

	canvas := l.canvas.Bounds()
	imgRect := l.imageRect(ui.Rect{W: canvas.W, H: canvas.H})
	toWin := func(nx, ny float32) ui.Point {
		return ui.Point{
			X: canvas.X + imgRect.X + imgRect.W*nx,
			Y: canvas.Y + imgRect.Y + imgRect.H*ny,
		}
	}

	// 1. Drop 3 numbered spatial pins on the image without closing the session.
	p1 := toWin(0.20, 0.25)
	p2Old := toWin(0.50, 0.50)
	p3 := toWin(0.80, 0.75)
	clickPoint(v, p1)
	clickPoint(v, p2Old)
	clickPoint(v, p3)

	d := l.draft()
	if len(d.marks) != 3 {
		t.Fatalf("expected 3 spatial pins dropped, got %d", len(d.marks))
	}
	for i, m := range d.marks {
		if m.Kind != "pin" || m.Number != i+1 {
			t.Fatalf("pin %d has wrong kind/number: %+v", i, m)
		}
	}
	if s.commentStore().active.Peek() != nil {
		t.Fatal("pin tool should stay non-blocking in multi-pin layer without opening modal popover")
	}

	// 2. Assign instructions to each pin in the editable spatial pin layer.
	instructions := []string{"把标题改成深蓝色", "把中间按钮放大 20%", "移除右下角水印"}
	for i, inst := range instructions {
		d.pinDraft(d.marks[i]).Set(inst)
		d.marks[i].Comment = inst
	}
	l.changed()
	settle(v)

	// 3. Drag pin #2 from (50%, 50%) to a new coordinate (35%, 72%) and verify instruction is preserved!
	p2New := toWin(0.35, 0.72)
	v.Drag(p2Old, p2New)
	settle(v)

	if len(d.marks) != 3 {
		t.Fatalf("dragging existing pin #2 should reposition, not create a 4th pin (got %d)", len(d.marks))
	}
	movedPt := d.marks[1].Points[0]
	if math.Abs(movedPt.X-0.35) > 0.05 || math.Abs(movedPt.Y-0.72) > 0.05 {
		t.Fatalf("expected pin #2 moved near (0.35, 0.72), got (%.2f, %.2f)", movedPt.X, movedPt.Y)
	}
	if d.marks[1].Comment != instructions[1] {
		t.Fatalf("dragging pin #2 lost its attached instruction: got %q, want %q", d.marks[1].Comment, instructions[1])
	}

	// 4. Enable "下轮保留标注层" and submit all 3 spatial anchors in ONE batch!
	viewerClick(t, v, s.tr("下轮保留标注层", "Keep layer next round"))
	if !d.keepLayer.Peek() {
		t.Fatal("expected keepLayer toggle enabled")
	}
	submitLbl := s.tr("一次提交全部 3 处锚点改动", "Submit all 3 pin edits")
	if !v.HasText(submitLbl) {
		t.Fatalf("missing multi-pin batch submit button %q in %v", submitLbl, v.Texts())
	}
	viewerClick(t, v, submitLbl)
	mediaWait(t, s, func() bool { return len(backend.getPrompts()) == 1 })
	settle(v)

	// Layer should be preserved because keepLayer was toggled ON!
	if s.lightbox.Peek() != l || len(l.draft().marks) != 3 {
		t.Fatalf("expected pin layer preserved when keepLayer=true, lightbox=%v marks=%d", s.lightbox.Peek() == l, len(l.draft().marks))
	}

	// Verify structured prompt maps all 3 pins with updated coordinates and instructions.
	prompts := backend.getPrompts()
	if len(prompts) != 1 {
		t.Fatalf("expected 1 single batch turn, got %d", len(prompts))
	}
	prompt := prompts[0]
	for _, want := range []string{"[multi-pin-edit]", "#1", "#2", "#3", instructions[0], instructions[1], instructions[2], "35%"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("batch prompt missing %q:\n%s", want, prompt)
		}
	}

	// Verify ONE flattened PNG attachment containing all 3 rendered numbered pins (at pin #2's NEW coordinate!).
	imgBatches := backend.getImages()
	if len(imgBatches) != 1 || len(imgBatches[0]) != 1 || imgBatches[0][0].MimeType != "image/png" {
		t.Fatalf("expected 1 turn with 1 flattened PNG image attachment, got %+v", imgBatches)
	}
	flatBytes, err := base64.StdEncoding.DecodeString(imgBatches[0][0].Data)
	if err != nil {
		t.Fatal(err)
	}
	flatImg, err := png.Decode(bytes.NewReader(flatBytes))
	if err != nil {
		t.Fatal(err)
	}
	if flatImg.Bounds().Dx() != 240 || flatImg.Bounds().Dy() != 160 {
		t.Fatalf("unexpected flattened PNG bounds: %v", flatImg.Bounds())
	}
	bgColor := flatImg.At(0, 0)
	for i, m := range d.marks {
		px := int(m.Points[0].X*240 + 0.5)
		py := int(m.Points[0].Y*160 + 0.5)
		// Check crisp pin badge painted around (px, py) (white outer ring at offset 12-13px or center glyph).
		foundMarkPixel := false
		for dy := -13; dy <= 13 && !foundMarkPixel; dy++ {
			for dx := -13; dx <= 13; dx++ {
				if flatImg.At(px+dx, py+dy) != bgColor {
					foundMarkPixel = true
					break
				}
			}
		}
		if !foundMarkPixel {
			t.Fatalf("flattened PNG missing rendered badge for pin #%d at (%d, %d)", i+1, px, py)
		}
	}
	// Verify pin #2's OLD coordinate (50%, 50% -> 120, 80) is untouched background color!
	if flatImg.At(120, 80) != bgColor {
		t.Fatalf("flattened PNG still painted pin #2 at old position (120, 80) instead of moved position")
	}

	// 5. Verify WebView Multi-Pin Parity (drop 2 pins and drag pin #1 on PDF/WebView overlay).
	ws := viewerEnv(t).s
	pdfDoc := viewerOpen(t, ws, "layout.pdf", viewerPDF())
	wv := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		ui.Dynamic(func() { _ = ws.revSig().Get(); _ = ws.rightRevSig().Get(); ws.renderArtifactViewer(pdfDoc.host) })
		ws.renderSelectionCommentOverlay()
	}, 820, 640)
	settle(wv)
	viewerClick(t, wv, ws.tr("划区批注", "Mark area"))
	viewerClick(t, wv, ws.tr("多点锚定", "Pin"))
	ann := pdfDoc.host.annotationState()
	ov := ann.overlay.Bounds()
	wp1 := ui.Point{X: ov.X + 100, Y: ov.Y + 100}
	wp2 := ui.Point{X: ov.X + 240, Y: ov.Y + 200}
	clickPoint(wv, wp1)
	clickPoint(wv, wp2)
	if len(ann.pageMarks) != 2 || ann.pageMarks[0].Kind != "pin" || ann.pageMarks[1].Number != 2 {
		t.Fatalf("expected 2 WebView spatial pins, got %+v", ann.pageMarks)
	}
	wp1New := ui.Point{X: ov.X + 160, Y: ov.Y + 140}
	wv.Drag(wp1, wp1New)
	settle(wv)
	if len(ann.pageMarks) != 2 {
		t.Fatalf("dragging WebView pin #1 duplicated pin: count=%d", len(ann.pageMarks))
	}
	if math.Abs(ann.pageMarks[0].docPoints[0][0]-160) > 6 || math.Abs(ann.pageMarks[0].docPoints[0][1]-140) > 6 {
		t.Fatalf("expected WebView pin #1 moved near (160, 140), got %+v", ann.pageMarks[0].docPoints[0])
	}
}
