package loop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/modules"
)

func TestDeclarativeLoopPackValidation(t *testing.T) {
	validJSON := []byte(`{
		"schema_version": 3,
		"id": "loop-pack-retail",
		"name": "零售门店巡检包",
		"version": "1.0.0",
		"loop_pack": {
			"pack_schema": 1,
			"domain": "ops",
			"templates": [{
				"id": "store-price-audit",
				"title": "门店价签与库存巡检",
				"objective": "检查各门店价签与总部指导价偏差"
			}],
			"metrics": [{
				"id": "price_mismatch",
				"name": "价签冲突数",
				"source_kind": "project_files",
				"op": "conflict_pairs",
				"direction": "down"
			}]
		}
	}`)
	if m, err := modules.ParseManifest(validJSON); err != nil {
		t.Fatalf("expected valid declarative loop_pack to parse, got: %v", err)
	} else if err := modules.ValidateManifest(m, nil); err != nil {
		t.Fatalf("expected valid declarative loop_pack to validate, got: %v", err)
	}

	unsafeExecJSON := []byte(`{
		"schema_version": 3,
		"id": "loop-pack-bad",
		"name": "Bad Pack",
		"version": "1.0.0",
		"permissions": {"native_execution": true},
		"loop_pack": {
			"pack_schema": 1,
			"templates": [{"id": "t1", "title": "T", "objective": "O"}]
		}
	}`)
	if m, err := modules.ParseManifest(unsafeExecJSON); err == nil {
		if err := modules.ValidateManifest(m, nil); err == nil {
			t.Fatalf("expected loop_pack with native_execution to be rejected")
		}
	}
}

func TestCrossProjectLoopsEndToEnd(t *testing.T) {
	root := t.TempDir()
	projPricingDir := filepath.Join(root, "proj-pricing")
	projSalesDir := filepath.Join(root, "proj-sales")
	projLegalDir := filepath.Join(root, "proj-legal")
	for _, d := range []string{projPricingDir, projSalesDir, projLegalDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Seed cross-project pricing contradiction ("企业版席位费: 299 元" vs "399 元")
	mustWriteFile(t, filepath.Join(projPricingDir, "pricing_2027.md"),
		"# 2027 官方定价规范\n\n企业版席位费：399 元\nSLA响应时限：2 小时\n")
	mustWriteFile(t, filepath.Join(projSalesDir, "client_quote.md"),
		"# 华东大客户报价单\n\n企业版席位费：299 元\n- [ ] 承诺：周五前补发安全白皮书与压测报告\n")
	mustWriteFile(t, filepath.Join(projSalesDir, "pipeline.csv"),
		"客户,阶段,最后跟进,负责人\n星河制造,商务谈判,2026-11-15,林涛\n云帆物流,初步接触,2026-12-30,陈晨\n")

	// 2. Seed legal contracts: 1 missing liability cap, 1 with liability cap + upcoming renewal, 1 unreadable binary PDF
	mustWriteFile(t, filepath.Join(projLegalDir, "vendor_contract_a.md"),
		"# 技术采购服务合同 A\n甲方：星河科技\n服务内容：年度维保支持。\n到期前 15 天未书面通知终止则自动续期，到期日期 2027-01-18。\n")
	mustWriteFile(t, filepath.Join(projLegalDir, "vendor_contract_b.md"),
		"# 软件许可协议 B\n双方累计赔偿责任上限不超过合同总额 100%。\n")
	mustWriteBytes(t, filepath.Join(projLegalDir, "scanned_agreement.pdf"), []byte{0x25, 0x50, 0x44, 0x46, 0x00, 0xff})

	st, err := OpenStore(filepath.Join(root, "loops", "loops.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	fixedNow := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	svc := NewService(st, func() []ProjectRef {
		return []ProjectRef{
			{ID: "proj-pricing", Title: "产品定价规范库", Scope: "personal", Dir: projPricingDir},
			{ID: "proj-sales", Title: "华东大客户销售", Scope: "lan", Dir: projSalesDir},
			{ID: "proj-legal", Title: "法务合同台账", Scope: "cloud", Dir: projLegalDir},
		}
	})
	svc.SetClock(func() time.Time { return fixedNow })

	// ---- A. Knowledge Base Cross-Project Loop + 0-Token Gate + Resolution Delta ----
	kbPack := BuiltinLoopPacks()[0]
	var kbMetrics []MetricSpec
	for _, m := range kbPack.Spec.Metrics {
		kbMetrics = append(kbMetrics, MetricSpec{Def: m})
	}
	kbLoop, err := st.CreateLoop(Loop{
		PackID:      kbPack.ID,
		TemplateID:  kbPack.Spec.Templates[0].ID,
		Title:       kbPack.Spec.Templates[0].Title,
		Icon:        kbPack.Spec.Templates[0].Icon,
		Domain:      "kb",
		Objective:   kbPack.Spec.Templates[0].Objective,
		RubricMD:    kbPack.Spec.Templates[0].RubricMarkdown,
	}, kbMetrics)
	if err != nil {
		t.Fatalf("CreateLoop(kb): %v", err)
	}

	run1, err := svc.RunLoop(context.Background(), kbLoop.ID, false)
	if err != nil {
		t.Fatalf("RunLoop baseline: %v", err)
	}
	if run1.Status != "completed" || run1.NewInsights < 1 {
		t.Fatalf("expected baseline conflict discovery, got %+v", run1)
	}

	// Second scheduled run 10 minutes later with zero edits MUST hit the 0-Token Gate!
	fixedNow = fixedNow.Add(10 * time.Minute)
	run2, err := svc.RunLoop(context.Background(), kbLoop.ID, false)
	if err != nil {
		t.Fatalf("RunLoop gate check: %v", err)
	}
	if run2.Status != "gate_closed" || run2.TokensUsed != 0 {
		t.Fatalf("expected gate_closed at 0 tokens, got %+v", run2)
	}

	// Start Option A on the cross-project pricing conflict -> produces staged ChangeSet with unified diff & 3-way merge!
	kbInsights, err := st.ListInsights(kbLoop.ID, InsightActive)
	if err != nil || len(kbInsights) == 0 {
		t.Fatalf("ListInsights: err=%v len=%d", err, len(kbInsights))
	}
	if len(kbInsights[0].Solutions) != 2 {
		t.Fatalf("expected upfront A/B solutions on rank-1 insight, got %d", len(kbInsights[0].Solutions))
	}
	cs, err := svc.StartSolution(kbInsights[0].Solutions[0].ID)
	if err != nil {
		t.Fatalf("StartSolution: %v", err)
	}
	if cs.Status != ChangeSetInReview || len(cs.Items) == 0 || !strings.Contains(cs.Items[0].DiffPreview, "+++ b/") {
		t.Fatalf("expected staged ChangeSet with diff preview, got %+v", cs)
	}
	merged, conflict := MergeChangeItem(cs.Items[0], cs.Items[0].BaseContent)
	if conflict || !strings.Contains(merged, "口径对齐修订") {
		t.Fatalf("MergeChangeItem failed: conflict=%v merged=%q", conflict, merged)
	}

	// Fix the conflicting price on disk -> next run resolves the Insight & records -1 metric delta!
	mustWriteFile(t, filepath.Join(projSalesDir, "client_quote.md"),
		"# 华东大客户报价单\n\n企业版席位费：399 元\n")
	run3, err := svc.RunLoop(context.Background(), kbLoop.ID, false)
	if err != nil || run3.Status != "completed" {
		t.Fatalf("RunLoop after fix: err=%v run=%+v", err, run3)
	}
	ovAfter, _ := svc.BuildOverview(kbLoop)
	if ovAfter.SuggestionsCount != 0 || ovAfter.ResolvedCount != 1 {
		t.Fatalf("expected conflict insight auto-resolved (active=0, resolved=1), got %+v", ovAfter)
	}
	if ovAfter.Metrics[0].LatestRes == nil || ovAfter.Metrics[0].LatestRes.FormattedDelta != "-1" {
		t.Fatalf("expected metric delta -1 after resolving conflict, got %+v", ovAfter.Metrics[0].LatestRes)
	}

	// ---- B. Legal Fact Register 3-State Absence Proof (present | absent | unknown) ----
	legalLoopDraft, legalDefs := SynthesizeCustomLoopFromPrompt("检查所有项目合同有没有漏写违约赔偿上限和自动续期窗口")
	var legalSpecs []MetricSpec
	for _, d := range legalDefs {
		legalSpecs = append(legalSpecs, MetricSpec{Def: d})
	}
	legalLoop, err := st.CreateLoop(legalLoopDraft, legalSpecs)
	if err != nil {
		t.Fatalf("CreateLoop(legal): %v", err)
	}
	if _, err := svc.RunLoop(context.Background(), legalLoop.ID, true); err != nil {
		t.Fatalf("RunLoop(legal): %v", err)
	}
	legalOV, _ := svc.BuildOverview(legalLoop)
	if len(legalOV.Metrics) < 2 || legalOV.Metrics[0].LatestRes == nil {
		t.Fatalf("missing legal metrics: %+v", legalOV)
	}
	capMetric := legalOV.Metrics[0].LatestRes
	if capMetric.Value != 1 || capMetric.UnknownCount != 1 || capMetric.ReadableTotal != 3 {
		t.Fatalf("expected 1 absent contract, 1 unknown binary PDF out of 3 total; got %+v", capMetric)
	}
	if !strings.Contains(capMetric.ProvenanceLabel(), "2/3 份可读") {
		t.Fatalf("expected transparent readability provenance '2/3 份可读', got %q", capMetric.ProvenanceLabel())
	}

	// ---- C. 3-Strike Taste Signal -> RUBRIC.md Distillation Card ( while protecting must_report! ) ----
	salesDraft, salesDefs := SynthesizeCustomLoopFromPrompt("跟进大客户销售商机停滞与纪要承诺")
	var salesSpecs []MetricSpec
	for _, d := range salesDefs {
		salesSpecs = append(salesSpecs, MetricSpec{Def: d})
	}
	salesLoop, _ := st.CreateLoop(salesDraft, salesSpecs)
	_, _ = svc.RunLoop(context.Background(), salesLoop.ID, true)
	salesIns, _ := st.ListInsights(salesLoop.ID, InsightActive)
	if len(salesIns) == 0 {
		t.Fatalf("expected stalled deal insight in sales loop")
	}
	// Fire 3 consistent style/importance signals on non-must_report rule "sales-stalled-deal"
	var rubCard *RubricSuggestion
	for i := 0; i < 3; i++ {
		rubCard, err = st.DismissInsight(salesIns[0].ID, SignalNotImportant, "sales-stalled-deal", "战略长周期客户允许按月跟进")
		if err != nil {
			t.Fatalf("DismissInsight(%d): %v", i, err)
		}
	}
	if rubCard == nil || rubCard.SignalCount < 3 {
		t.Fatalf("expected RubricSuggestion bubble after 3 consistent dismissals, got %+v", rubCard)
	}
	updatedSalesLoop, err := st.DecideRubricSuggestion(rubCard.ID, true)
	if err != nil || !strings.Contains(updatedSalesLoop.RubricMD, "战略长周期客户允许按月跟进") {
		t.Fatalf("expected accepted rubric rule appended to Loop.RubricMD, got %q (err=%v)", updatedSalesLoop.RubricMD, err)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustWriteBytes(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
