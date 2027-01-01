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

	// Unsupported third-party extractor fact_type must be rejected upfront (L-42)
	unsupportedExtJSON := []byte(`{
		"schema_version": 3,
		"id": "loop-pack-unimpl",
		"name": "Unimplemented Extractor Pack",
		"version": "1.0.0",
		"loop_pack": {
			"pack_schema": 1,
			"templates": [{"id": "t1", "title": "T", "objective": "O"}],
			"extractors": [{
				"id": "ghost_ext",
				"title": "Ghost",
				"fact_type": "unknown_magic_fact",
				"fields": [{"name": "x", "kind": "string"}]
			}]
		}
	}`)
	if m, err := modules.ParseManifest(unsupportedExtJSON); err == nil {
		if err := modules.ValidateManifest(m, nil); err == nil {
			t.Fatalf("expected unsupported extractor fact_type to fail validation")
		}
	}
}

func TestDateParserAll366DaysNoTruncation(t *testing.T) {
	// Regression for L-04: leap year 2028 has all 366 calendar days; two-digit days 10..31 must never truncate!
	start := time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)
	for d := 0; d < 366; d++ {
		want := start.AddDate(0, 0, d)
		for _, sample := range []string{
			want.Format("2006-01-02"),
			want.Format("2006/1/2"),
			want.Format("2006年01月02日"),
			"最后跟进：" + want.Format("2006-01-02") + "（电话确认）",
		} {
			got, ok := parseFlexibleDate(sample)
			if !ok || !got.Equal(want) {
				t.Fatalf("parseFlexibleDate(%q) = (%v, %v), want %v", sample, got, ok, want)
			}
		}
	}
}

func TestCrossProjectLoopsEndToEnd(t *testing.T) {
	root := t.TempDir()
	projPricingDir := filepath.Join(root, "proj-pricing")
	projSalesDir := filepath.Join(root, "proj-sales")
	projLegalDir := filepath.Join(root, "proj-legal")
	projVaultDir := filepath.Join(root, "proj-vault")
	for _, d := range []string{projPricingDir, projSalesDir, projLegalDir, projVaultDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Seed cross-project pricing contradiction ("企业版席位费: 299 元" vs "399 元")
	mustWriteFile(t, filepath.Join(projPricingDir, "pricing_2027.md"),
		"# 2027 官方定价规范\n\n企业版席位费：399 元\nSLA响应时限：2 小时\n")
	mustWriteFile(t, filepath.Join(projSalesDir, "client_quote.md"),
		"# 华东大客户报价单\n\n企业版席位费：299 元\n\n## 结算条款\n备注：按季度结算。\n")
	mustWriteFile(t, filepath.Join(projSalesDir, "customer_meeting_notes.md"),
		"# 客户周会沟通纪要\n- [ ] 承诺客户：周五前补发安全白皮书与压测报告\n")
	mustWriteFile(t, filepath.Join(projSalesDir, "pipeline.csv"),
		"\xEF\xBB\xBF客户,阶段,最后跟进,负责人\n星河制造,商务谈判,2026-11-15,林涛\n天枢能源,报价,2026-11-20,林涛\n瀚海医药,待续约,2026-12-01,陈晨\n云帆物流,初步接触,2026-12-30,陈晨\n")

	// Vault project with a secret price that MUST NOT leak into default "all projects" Loops (L-01)!
	mustWriteFile(t, filepath.Join(projVaultDir, "vault_secret.md"),
		"# 董事会私密底价\n\n企业版席位费：99 元\n")

	// Non-contract files containing "nda" / "采购" / "OVERVIEW.md" that MUST NOT be misclassified as contracts (L-09)!
	mustWriteFile(t, filepath.Join(projLegalDir, "OVERVIEW.md"),
		"# 项目总览\n本项目汇总采购协议与保密规范。\n")
	mustWriteFile(t, filepath.Join(projLegalDir, "Monday_agenda.md"),
		"# Monday Sync Agenda\nReview calendar and brand standards.\n")

	// 2. Seed legal contracts: 1 missing liability cap, 1 with liability cap + upcoming renewal, 1 unreadable binary PDF
	mustWriteFile(t, filepath.Join(projLegalDir, "vendor_contract_a.md"),
		"# 技术采购服务合同 A\n签约日期：2024-03-05\n甲方：星河科技\n乙方：云图软件\n服务内容：年度维保支持。\n到期前 15 天未书面通知终止则自动续期，到期日期 2027-01-18。\n")
	mustWriteFile(t, filepath.Join(projLegalDir, "vendor_contract_b.md"),
		"# 软件许可协议 B\n甲方：星河科技\n乙方：瀚海数据\n双方累计赔偿责任上限不超过合同总额 100%。\n")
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
			{ID: "proj-vault", Title: "董事会私密金库", Scope: "isolated", Isolated: true, Dir: projVaultDir},
		}
	})
	svc.SetClock(func() time.Time { return fixedNow })

	// ---- A. Knowledge Base Cross-Project Loop + 0-Token Stat Fast-Gate + Option A Real Replacement + Base-Anchored 3-Way Merge ----
	kbPack := BuiltinLoopPacks()[0]
	var kbMetrics []MetricSpec
	for _, m := range kbPack.Spec.Metrics {
		kbMetrics = append(kbMetrics, MetricSpec{Def: m})
	}
	kbLoop, err := st.CreateLoop(Loop{
		PackID:     kbPack.ID,
		TemplateID: kbPack.Spec.Templates[0].ID,
		Title:      kbPack.Spec.Templates[0].Title,
		Icon:       kbPack.Spec.Templates[0].Icon,
		Domain:     "kb",
		Objective:  kbPack.Spec.Templates[0].Objective,
		RubricMD:   kbPack.Spec.Templates[0].RubricMarkdown,
	}, kbMetrics)
	if err != nil {
		t.Fatalf("CreateLoop(kb): %v", err)
	}

	run1, err := svc.RunLoop(context.Background(), kbLoop.ID, false)
	if err != nil {
		t.Fatalf("RunLoop baseline: %v", err)
	}
	if run1.Status != "completed" || run1.NewInsights != 1 {
		t.Fatalf("expected exactly 1 conflict discovery (vault excluded!), got %+v", run1)
	}

	// Second scheduled run 10 minutes later with zero edits MUST hit the <2ms 0-Token QuickStat Gate!
	fixedNow = fixedNow.Add(10 * time.Minute)
	run2, err := svc.RunLoop(context.Background(), kbLoop.ID, false)
	if err != nil {
		t.Fatalf("RunLoop gate check: %v", err)
	}
	if run2.Status != "gate_closed" || run2.TokensUsed != 0 {
		t.Fatalf("expected gate_closed at 0 tokens, got %+v", run2)
	}

	// Simulate user editing a DIFFERENT section of client_quote.md BEFORE clicking StartSolution (L-06 & L-07)!
	mustWriteFile(t, filepath.Join(projSalesDir, "client_quote.md"),
		"# 华东大客户报价单\n\n企业版席位费：299 元\n\n## 结算条款\n备注：按年度分两期结算（商务已确认）。\n")

	kbInsights, err := st.ListInsights(kbLoop.ID, InsightActive)
	if err != nil || len(kbInsights) == 0 {
		t.Fatalf("ListInsights: err=%v len=%d", err, len(kbInsights))
	}
	cs, err := svc.StartSolution(kbInsights[0].Solutions[0].ID)
	if err != nil {
		t.Fatalf("StartSolution: %v", err)
	}
	if cs.Status != ChangeSetInReview || len(cs.Items) == 0 {
		t.Fatalf("expected clean 3-way merged ChangeSet preserving user edit, got %+v", cs)
	}
	liveBytes, _ := os.ReadFile(filepath.Join(projSalesDir, "client_quote.md"))
	merged, conflict := MergeChangeItem(cs.Items[0], string(liveBytes))
	if conflict {
		t.Fatalf("expected clean 3-way merge, got conflict:\n%s", merged)
	}
	if !strings.Contains(merged, "399 元") || strings.Contains(merged, "299 元") {
		t.Fatalf("expected Option A to replace 299 元 with 399 元 (L-07), got:\n%s", merged)
	}
	if !strings.Contains(merged, "按年度分两期结算（商务已确认）") {
		t.Fatalf("expected base-anchored 3-way merge to preserve user's intermediate edit (L-06), got:\n%s", merged)
	}

	// Write the merged Option A output to disk -> next run auto-resolves the Insight & records -1 metric delta!
	mustWriteFile(t, filepath.Join(projSalesDir, "client_quote.md"), merged)
	run3, err := svc.RunLoop(context.Background(), kbLoop.ID, false)
	if err != nil || run3.Status != "completed" {
		t.Fatalf("RunLoop after Option A apply: err=%v run=%+v", err, run3)
	}
	ovAfter, _ := svc.BuildOverview(kbLoop)
	if ovAfter.SuggestionsCount != 0 || ovAfter.ResolvedCount != 1 {
		t.Fatalf("expected conflict insight auto-resolved (active=0, resolved=1), got %+v", ovAfter)
	}
	if ovAfter.Metrics[0].LatestRes == nil || ovAfter.Metrics[0].LatestRes.FormattedDelta != "-1" {
		t.Fatalf("expected metric delta -1 after resolving conflict, got %+v", ovAfter.Metrics[0].LatestRes)
	}

	// Verify 0 orphan evidence bloat after repeated runs (P2-1)
	var orphanEv int
	_ = st.db.QueryRow(`SELECT COUNT(*) FROM evidence WHERE id NOT IN (SELECT evidence_id FROM insight_evidence)`).Scan(&orphanEv)
	if orphanEv != 0 {
		t.Fatalf("expected 0 orphan evidence rows, got %d", orphanEv)
	}

	// ---- B. Legal Fact Register 3-State Absence Proof + Stale Fact Retirement on Fix (L-05 / L-09 / L-13) ----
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
	capMetric := legalOV.Metrics[0].LatestRes
	if capMetric == nil || capMetric.Value != 1 || capMetric.UnknownCount != 1 || capMetric.ReadableTotal != 3 {
		t.Fatalf("expected 1 absent contract, 1 unknown binary PDF out of 3 total (ignoring OVERVIEW.md & Monday_agenda.md); got %+v", capMetric)
	}
	if !strings.Contains(capMetric.ProvenanceLabel(), "2/3 份可读") {
		t.Fatalf("expected transparent readability provenance '2/3 份可读', got %q", capMetric.ProvenanceLabel())
	}

	// Add the missing liability cap clause to vendor_contract_a.md -> re-running MUST retire stale absent fact & drop metric to 0!
	mustWriteFile(t, filepath.Join(projLegalDir, "vendor_contract_a.md"),
		"# 技术采购服务合同 A\n甲方：星河科技\n乙方：云图软件\n累计赔偿责任总额不超过合同总额 100%。\n到期前 15 天未书面通知终止则自动续期，到期日期 2027-01-18。\n")
	if _, err := svc.RunLoop(context.Background(), legalLoop.ID, true); err != nil {
		t.Fatalf("RunLoop(legal after clause fix): %v", err)
	}
	legalOV2, _ := svc.BuildOverview(legalLoop)
	if legalOV2.Metrics[0].LatestRes.Value != 0 {
		t.Fatalf("expected missing_liability_cap_contracts to drop to 0 after fixing contract (L-05), got %+v", legalOV2.Metrics[0].LatestRes)
	}

	// ---- C. 3-Strike Distinct Taste Signals -> RUBRIC.md Distillation Card (L-36 & L-25) ----
	salesDraft, salesDefs := SynthesizeCustomLoopFromPrompt("跟进大客户销售商机停滞与纪要承诺")
	var salesSpecs []MetricSpec
	for _, d := range salesDefs {
		salesSpecs = append(salesSpecs, MetricSpec{Def: d})
	}
	salesLoop, _ := st.CreateLoop(salesDraft, salesSpecs)
	_, _ = svc.RunLoop(context.Background(), salesLoop.ID, true)
	salesIns, _ := st.ListInsights(salesLoop.ID, InsightActive)
	var stalledIns []Insight
	for _, it := range salesIns {
		if it.RuleID == "sales-stalled-deal" {
			stalledIns = append(stalledIns, it)
		}
	}
	if len(stalledIns) < 3 {
		t.Fatalf("expected 3 stalled deal insights from UTF-8 BOM CSV, got %d", len(stalledIns))
	}
	// Clicking 3 times on the SAME insight must NOT fire 3-strike card (L-36)
	for i := 0; i < 3; i++ {
		if card, _ := st.DismissInsight(stalledIns[0].ID, SignalNotImportant, "sales-stalled-deal", ""); card != nil {
			t.Fatalf("expected duplicate dismissals on same insight not to trigger 3-strike bubble")
		}
	}
	// Dismissing 2 more distinct stalled-deal insights reaches 3 distinct targets -> triggers distillation bubble!
	_, _ = st.DismissInsight(stalledIns[1].ID, SignalNotImportant, "sales-stalled-deal", "战略长周期客户允许忽略超期提醒")
	rubCard, err := st.DismissInsight(stalledIns[2].ID, SignalNotImportant, "sales-stalled-deal", "战略长周期客户允许忽略超期提醒")
	if err != nil || rubCard == nil || rubCard.SignalCount < 3 {
		t.Fatalf("expected RubricSuggestion bubble after 3 distinct dismissals, got %+v (err=%v)", rubCard, err)
	}
	updatedSalesLoop, err := st.DecideRubricSuggestion(rubCard.ID, true)
	if err != nil || !strings.Contains(updatedSalesLoop.RubricMD, "重点商机超期停滞") {
		t.Fatalf("expected localized rule appended to Loop.RubricMD, got %q (err=%v)", updatedSalesLoop.RubricMD, err)
	}
}

func TestScannerSymlinkEscapeAndShortSpanHashSafety(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "proj")
	outsideDir := filepath.Join(root, "outside")
	_ = os.MkdirAll(projDir, 0o700)
	_ = os.MkdirAll(outsideDir, 0o700)

	secretFile := filepath.Join(outsideDir, "secret.md")
	mustWriteFile(t, secretFile, "董事会机密报价：99999 元\n")
	mustWriteFile(t, filepath.Join(projDir, "legit.md"), "普通文档：100 元\n")
	_ = os.Symlink(secretFile, filepath.Join(projDir, "escape.md"))

	l := Loop{ID: "l1", Domain: "kb"}
	snap := ScanProjects(l, []ProjectRef{{ID: "p1", Title: "P1", Dir: projDir}}, time.Now())
	for _, f := range snap.Files {
		if strings.Contains(f.RelPath, "escape.md") || strings.Contains(f.Content, "董事会机密报价") {
			t.Fatalf("expected symlink pointing outside project root to be blocked (P0-3), got %+v", f)
		}
	}
	if got := shortHash("", 12); got == "" {
		t.Fatalf("expected safe fallback for empty SpanHash (P0-4)")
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
