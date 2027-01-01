package loop

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentlite/internal/artifact/formats"
	"agentlite/internal/memory"
	"agentlite/internal/modules/oabridge/sheetscore"
)

func buildSplitRunDOCX(t *testing.T, paragraphs []string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	writePart := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}

	writePart("[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
</Types>`)
	writePart("_rels/.rels", `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
</Relationships>`)
	writePart("word/_rels/document.xml.rels", `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/officeDocument/2006/relationships"></Relationships>`)

	var bodyXML strings.Builder
	bodyXML.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`)
	for _, p := range paragraphs {
		runes := []rune(p)
		mid := len(runes) / 2
		// Intentionally split across two <w:r> runs to test split-run DOCX patching!
		bodyXML.WriteString(`<w:p><w:r><w:rPr><w:b/></w:rPr><w:t xml:space="preserve">`)
		bodyXML.WriteString(escapeXMLText(string(runes[:mid])))
		bodyXML.WriteString(`</w:t></w:r><w:r><w:t xml:space="preserve">`)
		bodyXML.WriteString(escapeXMLText(string(runes[mid:])))
		bodyXML.WriteString(`</w:t></w:r></w:p>`)
	}
	bodyXML.WriteString(`<w:sectPr/></w:body></w:document>`)
	writePart("word/document.xml", bodyXML.String())

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSemanticExtractionCacheGroundingAndZeroTokenDiscipline(t *testing.T) {
	dir := t.TempDir()
	projDir := filepath.Join(dir, "marketing")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	promoFile := filepath.Join(projDir, "landing_copy.md")
	secretKey := "sk-live-9876543210abcdefghijklmnop"
	if err := os.WriteFile(promoFile, []byte("# 新品发布宣传稿\n\n我们的云引擎是全行业第一、国家级最高水准的零延迟系统。\n内部测试凭证："+secretKey+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := OpenStore(filepath.Join(dir, "loops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	svc := NewService(store, func() []ProjectRef {
		return []ProjectRef{{ID: "p-mkt", Title: "市场宣发项目", Dir: projDir}}
	})
	baseNow := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	curNow := baseNow
	svc.SetClock(func() time.Time { return curNow })

	var llmCalls atomic.Int32
	svc.SetLLM(func(_ context.Context, tier, _, prompt string, _ int) (string, int, error) {
		llmCalls.Add(1)
		if tier != "fast" {
			t.Errorf("expected fast tier, got %q", tier)
		}
		if strings.Contains(prompt, secretKey) || !strings.Contains(prompt, memory.RedactedSecret) {
			t.Errorf("expected secret redacted before LLM call, got prompt: %s", prompt)
		}
		// Return 1 valid grounded finding + 2 hallucinated/invented-number findings that Go MUST reject!
		resp := map[string]any{
			"findings": []map[string]any{
				{
					"severity":            "high",
					"title":               "宣传稿含有绝对化广告禁用词",
					"why":                 "使用了「全行业第一、国家级最高水准」绝对化用语，违反广告合规目标",
					"quote":               "我们的云引擎是全行业第一、国家级最高水准的零延迟系统。",
					"exact_original":      "全行业第一、国家级最高水准的零延迟系统",
					"exact_replacement":   "高可用、低延迟的企业级云引擎系统",
					"conservative_action": "法务审校替换绝对化措辞后再上线",
				},
				{
					"severity": "high",
					"title":    "面临 500 万元罚款风险", // Invented number "500" not in quote or goal -> must be dropped!
					"why":      "绝对化用语",
					"quote":    "我们的云引擎是全行业第一、国家级最高水准的零延迟系统。",
				},
				{
					"severity": "medium",
					"title":    "编造引文测试",
					"why":      "测试幻觉过滤",
					"quote":    "本产品保证 100% 稳赚不赔。", // Does not exist in file -> must be dropped!
				},
			},
		}
		b, _ := json.Marshal(resp)
		return string(b), 320, nil
	})

	// 1. Built-in pack template loop (SemanticMode == "off") MUST invoke LLM 0 times!
	packEntry := BuiltinLoopPacks()[0]
	tpl := packEntry.Spec.Templates[0]
	detLoop, err := store.CreateLoop(Loop{
		PackID:         packEntry.ID,
		TemplateID:     tpl.ID,
		Title:          tpl.Title,
		Domain:         packEntry.Spec.Domain,
		Objective:      tpl.Objective,
		SchedulePreset: "workday_morning",
		SemanticMode:   SemanticModeOff,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunLoop(context.Background(), detLoop.ID, true); err != nil {
		t.Fatal(err)
	}
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 LLM calls on built-in deterministic template loop, got %d", llmCalls.Load())
	}

	// 2. Free-form custom loop synthesized from natural language enables SemanticModeOn.
	customDraft, customMetrics := SynthesizeCustomLoopFromPrompt("审查所有对外宣传稿是否含有绝对化广告违禁词")
	if customDraft.SemanticMode != SemanticModeOn {
		t.Fatalf("expected SynthesizeCustomLoopFromPrompt to enable SemanticModeOn, got %q", customDraft.SemanticMode)
	}
	var mspecs []MetricSpec
	for _, m := range customMetrics {
		mspecs = append(mspecs, MetricSpec{Def: m})
	}
	semLoop, err := store.CreateLoop(customDraft, mspecs)
	if err != nil {
		t.Fatal(err)
	}

	rec1, err := svc.RunLoop(context.Background(), semLoop.ID, true)
	if err != nil {
		t.Fatalf("RunLoop(semantic baseline): %v", err)
	}
	if llmCalls.Load() != 1 || rec1.TokensUsed != 320 {
		t.Fatalf("expected 1 LLM call and 320 tokens, got calls=%d tokens=%d", llmCalls.Load(), rec1.TokensUsed)
	}
	active, err := store.ListInsights(semLoop.ID, InsightActive)
	if err != nil || len(active) != 1 {
		t.Fatalf("expected exactly 1 verified semantic insight (hallucinations dropped), got %d (err=%v)", len(active), err)
	}
	if active[0].RuleID != "ai-semantic-finding" || len(active[0].Solutions) != 2 {
		t.Fatalf("unexpected semantic insight: %+v", active[0])
	}
	if !strings.Contains(active[0].Solutions[0].DraftContent, "高可用、低延迟的企业级云引擎系统") {
		t.Fatalf("expected grounded Option A replacement in DraftContent, got: %s", active[0].Solutions[0].DraftContent)
	}

	// 3. Re-running manually when file is unchanged MUST hit semantic_cache (0 new LLM calls, insight preserved!).
	curNow = curNow.Add(10 * time.Minute)
	rec2, err := svc.RunLoop(context.Background(), semLoop.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if llmCalls.Load() != 1 || rec2.TokensUsed != 0 {
		t.Fatalf("expected 0 new LLM calls on unchanged manual re-run, got calls=%d tokens=%d", llmCalls.Load(), rec2.TokensUsed)
	}
	activeAfter, _ := store.ListInsights(semLoop.ID, InsightActive)
	if len(activeAfter) != 1 {
		t.Fatalf("expected cached semantic insight to remain active, got %d", len(activeAfter))
	}
}

func TestOfficeDOCXAndXLSXAndStudioProjectionAndPatching(t *testing.T) {
	dir := t.TempDir()
	projDir := filepath.Join(dir, "enterprise-deal")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Standard Markdown pricing reference:违约金日费率 = 0.10 %
	if err := os.WriteFile(filepath.Join(projDir, "standard_pricing.md"), []byte("# 标准商务规范\n企业级框架违约金日费率：0.10 %\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Split-run Word .docx contract missing liability cap AND having conflicting rate 0.05 %
	docxBytes := buildSplitRunDOCX(t, []string{
		"技术服务采购合同",
		"甲方：星海科技  乙方：智算软件",
		"第一条 企业级框架违约金日费率：0.05 %",
		"第二条 争议解决：提交北京仲裁委员会仲裁。",
	})
	docxPath := filepath.Join(projDir, "client_contract.docx")
	if err := os.WriteFile(docxPath, docxBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Studio Sheets workspace (sheet/sheet.json + workbook.xlsx with literal amounts AND a =SUM(B2:B3) formula!)
	studioSheetsDir := filepath.Join(projDir, "ar-studio-sheet")
	if err := sheetscore.Scaffold(studioSheetsDir, "应收账款台账"); err != nil {
		t.Fatal(err)
	}
	wb := sheetscore.NewWorkbook("应收账款台账")
	sh := wb.Sheets[0]
	sh.Cells[sheetscore.CellCoord{Row: 0, Col: 0}] = &sheetscore.Cell{Raw: sheetscore.StrVal("客户"), Cached: sheetscore.StrVal("客户")}
	sh.Cells[sheetscore.CellCoord{Row: 0, Col: 1}] = &sheetscore.Cell{Raw: sheetscore.StrVal("金额"), Cached: sheetscore.StrVal("金额")}
	sh.Cells[sheetscore.CellCoord{Row: 0, Col: 2}] = &sheetscore.Cell{Raw: sheetscore.StrVal("到期日"), Cached: sheetscore.StrVal("到期日")}
	sh.Cells[sheetscore.CellCoord{Row: 0, Col: 3}] = &sheetscore.Cell{Raw: sheetscore.StrVal("付款状态"), Cached: sheetscore.StrVal("付款状态")}

	sh.Cells[sheetscore.CellCoord{Row: 1, Col: 0}] = &sheetscore.Cell{Raw: sheetscore.StrVal("远航集团"), Cached: sheetscore.StrVal("远航集团")}
	sh.Cells[sheetscore.CellCoord{Row: 1, Col: 1}] = &sheetscore.Cell{Raw: sheetscore.NumVal(100), Cached: sheetscore.NumVal(100)}
	sh.Cells[sheetscore.CellCoord{Row: 1, Col: 2}] = &sheetscore.Cell{Raw: sheetscore.StrVal("2026-10-01"), Cached: sheetscore.StrVal("2026-10-01")}
	sh.Cells[sheetscore.CellCoord{Row: 1, Col: 3}] = &sheetscore.Cell{Raw: sheetscore.StrVal("逾期未付"), Cached: sheetscore.StrVal("逾期未付")}

	sh.Cells[sheetscore.CellCoord{Row: 2, Col: 0}] = &sheetscore.Cell{Raw: sheetscore.StrVal("蓝海物流"), Cached: sheetscore.StrVal("蓝海物流")}
	sh.Cells[sheetscore.CellCoord{Row: 2, Col: 1}] = &sheetscore.Cell{Raw: sheetscore.NumVal(250), Cached: sheetscore.NumVal(250)}
	sh.Cells[sheetscore.CellCoord{Row: 2, Col: 2}] = &sheetscore.Cell{Raw: sheetscore.StrVal("2026-12-28"), Cached: sheetscore.StrVal("2026-12-28")}
	sh.Cells[sheetscore.CellCoord{Row: 2, Col: 3}] = &sheetscore.Cell{Raw: sheetscore.StrVal("已付"), Cached: sheetscore.StrVal("已付")}

	// Dependent formula cell B4 = SUM(B2:B3) => 350
	sh.Cells[sheetscore.CellCoord{Row: 3, Col: 0}] = &sheetscore.Cell{Raw: sheetscore.StrVal("总计"), Cached: sheetscore.StrVal("总计")}
	sh.Cells[sheetscore.CellCoord{Row: 3, Col: 1}] = &sheetscore.Cell{Formula: "=SUM(B2:B3)"}
	wb.Recalculate()
	if err := sheetscore.WriteXLSXFile(filepath.Join(studioSheetsDir, "workbook.xlsx"), wb); err != nil {
		t.Fatal(err)
	}

	// 4. Studio Docs workspace (project/doc.json + project/pages/main.md + exports/ignore.md)
	studioDocsDir := filepath.Join(projDir, "sop-studio-doc")
	if err := os.MkdirAll(filepath.Join(studioDocsDir, "project", "pages"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(studioDocsDir, "exports"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(studioDocsDir, "project", "doc.json"), []byte(`{"v":1,"title":"商务SOP","tabs":[{"id":"main","title":"正文","file":"pages/main.md"}]}`), 0o644)
	_ = os.WriteFile(filepath.Join(studioDocsDir, "project", "pages", "main.md"), []byte("# 商务SOP\n支持响应时限：4 小时\n"), 0o644)
	_ = os.WriteFile(filepath.Join(studioDocsDir, "exports", "exported.md"), []byte("# 导出副本\n支持响应时限：99 小时\n"), 0o644)

	store, err := OpenStore(filepath.Join(dir, "loops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	svc := NewService(store, func() []ProjectRef {
		return []ProjectRef{{ID: "p-ent", Title: "企业大客户项目", Dir: projDir}}
	})
	svc.SetClock(func() time.Time { return time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC) })

	l, err := store.CreateLoop(Loop{
		Title:        "综合合同与应收巡检",
		Domain:       "custom",
		Objective:    "核查合同责任上限、跨文档费率冲突与逾期应收账款",
		SemanticMode: SemanticModeOff,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunLoop(context.Background(), l.ID, true); err != nil {
		t.Fatalf("RunLoop: %v", err)
	}

	insights, err := store.ListInsights(l.ID, InsightActive)
	if err != nil {
		t.Fatal(err)
	}
	foundDocxCap, foundDocxConflict, foundXlsxOverdue := false, false, false
	for _, ins := range insights {
		if strings.Contains(ins.Title, "支持响应时限") {
			t.Fatalf("exports/ directory should be ignored, but got false conflict: %s", ins.Title)
		}
		switch ins.RuleID {
		case "legal-missing-liability-cap":
			if strings.Contains(ins.Title, "client_contract.docx") {
				foundDocxCap = true
				// Patch the split-run .docx using Option A's EditOpsJSON!
				var ops []StructuredEdit
				if err := json.Unmarshal([]byte(ins.Solutions[0].EditOpsJSON), &ops); err != nil || len(ops) == 0 {
					t.Fatalf("expected EditOpsJSON on docx cap solution, got %q", ins.Solutions[0].EditOpsJSON)
				}
				patched, perr := PatchDOCXBytes(docxBytes, ops)
				if perr != nil {
					t.Fatalf("PatchDOCXBytes(append): %v", perr)
				}
				parsedDoc, derr := formats.ParseDOCX(patched)
				if derr != nil || !strings.Contains(parsedDoc.Text, "累计赔偿责任总额不超过") {
					t.Fatalf("patched docx missing appended liability cap: err=%v text=%q", derr, parsedDoc.Text)
				}
			}
		case "cross-doc-number-conflict":
			foundDocxConflict = true
		case "ops-overdue-receivable":
			if strings.Contains(ins.Title, "远航集团") {
				foundXlsxOverdue = true
			}
		}
	}
	if !foundDocxCap || !foundDocxConflict || !foundXlsxOverdue {
		t.Fatalf("expected docx cap=%v, docx conflict=%v, xlsx overdue=%v; insights=%+v",
			foundDocxCap, foundDocxConflict, foundXlsxOverdue, insights)
	}

	// Verify PatchDOCXBytes on split-run paragraph replacement ("0.05 %" -> "0.10 %")
	patchedConflictDocx, err := PatchDOCXBytes(docxBytes, []StructuredEdit{{
		Op:             "replace",
		ExpectOriginal: "0.05 %",
		Replacement:    "0.10 %",
	}})
	if err != nil {
		t.Fatalf("PatchDOCXBytes(split-run replace): %v", err)
	}
	parsedConflictDoc, _ := formats.ParseDOCX(patchedConflictDocx)
	if !strings.Contains(parsedConflictDoc.Text, "0.10 %") || strings.Contains(parsedConflictDoc.Text, "0.05 %") {
		t.Fatalf("split-run docx replacement failed: %s", parsedConflictDoc.Text)
	}

	// Verify PatchXLSXBytes updates literal cell B2 (100 -> 180), recalculates formula cell B4 (=SUM(B2:B3) => 430),
	// and refuses overwriting formula cell B4 itself!
	xlsxRaw, _ := os.ReadFile(filepath.Join(studioSheetsDir, "workbook.xlsx"))
	if _, ferr := PatchXLSXBytes(xlsxRaw, []StructuredEdit{{Sheet: "Sheet1", Cell: "B4", Replacement: "999"}}); ferr == nil {
		t.Fatalf("expected PatchXLSXBytes to refuse overwriting formula cell B4")
	}
	patchedXLSX, err := PatchXLSXBytes(xlsxRaw, []StructuredEdit{{
		Op:             "write_cell",
		Sheet:          "Sheet1",
		Cell:           "B2",
		ExpectOriginal: "100",
		Replacement:    "180",
	}})
	if err != nil {
		t.Fatalf("PatchXLSXBytes(B2): %v", err)
	}
	wbAfter, err := sheetscore.ReadXLSXBytes(patchedXLSX)
	if err != nil {
		t.Fatal(err)
	}
	sumCell := wbAfter.Sheets[0].Cells[sheetscore.CellCoord{Row: 3, Col: 1}]
	if sumCell == nil || sumCell.EffectiveValue().Num != 430 {
		t.Fatalf("expected dependent formula =SUM(B2:B3) recalculated to 430, got %+v", sumCell)
	}
}

func TestProposalStatusWriteBackAndRekeyProject(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "loops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	l, err := store.CreateLoop(Loop{
		Title:       "团队提案回写测试",
		Domain:      "kb",
		Objective:   "核对团队提案审批状态",
		ProjectIDs:  []string{"local-proj"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	insID := "ins_prop_1"
	solID := "sol_prop_1"
	// Persist an active insight & solution + a 2-item proposed ChangeSet
	svc := NewService(store, nil)
	_, err = svc.commitFullRun(l, "cfg1", WorkspaceSnapshot{}, RunRecord{
		ID: "run_p1", LoopID: l.ID, Kind: "baseline", Status: "completed", StartedAt: now, FinishedAt: now,
	}, nil, nil, nil, []Insight{{
		ID:         insID,
		LoopID:     l.ID,
		DedupeKey:  "dk_prop_1",
		RuleID:     "cross-doc-number-conflict",
		Category:   CategoryBigIdea,
		Priority:   PriorityHigh,
		Title:      "团队文档数值冲突",
		Body:       "测试提案回写",
		ProjectIDs: []string{"local-proj"},
		Status:     InsightActive,
		Solutions: []Solution{{
			ID:              solID,
			InsightID:       insID,
			Label:           "A",
			Title:           "方案 A",
			Summary:         "提交团队提案",
			SpecMD:          "Spec",
			DeliverableKind: DeliverProposalDiff,
			TargetProjectID: "local-proj",
			TargetPath:      "pricing.md",
			DraftContent:    "new",
		}},
	}}, nil, HealthAttention, "待审", 0)
	if err != nil {
		t.Fatalf("commitFullRun: %v", err)
	}

	cs, err := store.SaveChangeSet(ChangeSet{
		LoopID:     l.ID,
		InsightID:  insID,
		SolutionID: solID,
		Rev:        1,
		Status:     ChangeSetProposed,
		Items: []ChangeItem{
			{Kind: DeliverProposalDiff, Title: "Item 1", ProjectID: "local-proj", TargetPath: "a.md", ProposedContent: "a", ProposalID: "prop-101", State: "proposed"},
			{Kind: DeliverProposalDiff, Title: "Item 2", ProjectID: "local-proj", TargetPath: "b.md", ProposedContent: "b", ProposalID: "prop-102", State: "proposed"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if store.PendingProposalCount("local-proj") != 2 {
		t.Fatalf("expected PendingProposalCount=2, got %d", store.PendingProposalCount("local-proj"))
	}

	// Rekey local-proj -> team-proj-99 (P0-10)
	if err := store.RekeyProject("local-proj", "team-proj-99"); err != nil {
		t.Fatalf("RekeyProject: %v", err)
	}
	if store.PendingProposalCount("local-proj") != 0 || store.PendingProposalCount("team-proj-99") != 2 {
		t.Fatalf("expected PendingProposalCount migrated to team-proj-99, got %d", store.PendingProposalCount("team-proj-99"))
	}

	// 1. First proposal rejected -> still 1 pending, so ChangeSet stays proposed; then second applied -> partially_applied & insight stays active!
	decTime := now.Add(5 * time.Minute)
	touched, err := store.ApplyProposalDecisions("team-proj-99", []ProposalDecision{
		{ProposalID: "prop-101", Status: "rejected", DecidedBy: "@alice", DecidedAt: decTime},
	})
	if err != nil || len(touched) != 1 {
		t.Fatalf("ApplyProposalDecisions(1): err=%v touched=%v", err, touched)
	}
	csMid, _ := store.GetChangeSet(cs.ID)
	if csMid.Status != ChangeSetProposed || store.PendingProposalCount("team-proj-99") != 1 {
		t.Fatalf("expected ChangeSet still proposed while prop-102 pending, got %s", csMid.Status)
	}

	_, err = store.ApplyProposalDecisions("team-proj-99", []ProposalDecision{
		{ProposalID: "prop-102", Status: "applied", DecidedBy: "@bob", DecidedAt: decTime},
	})
	if err != nil {
		t.Fatal(err)
	}
	csPart, _ := store.GetChangeSet(cs.ID)
	if csPart.Status != ChangeSetPartiallyApplied || store.PendingProposalCount("team-proj-99") != 0 {
		t.Fatalf("expected partially_applied and 0 pending, got status=%s pending=%d", csPart.Status, store.PendingProposalCount("team-proj-99"))
	}
	insMid, _ := store.GetInsight(insID)
	if insMid.Status != InsightActive {
		t.Fatalf("expected insight to remain active when partially rejected, got %s", insMid.Status)
	}

	// 2. Single-item rev 2 proposal applied -> ChangeSetApplied AND InsightResolved!
	cs2, err := store.SaveChangeSet(ChangeSet{
		LoopID:     l.ID,
		InsightID:  insID,
		SolutionID: solID,
		Rev:        2,
		Status:     ChangeSetProposed,
		Items: []ChangeItem{
			{Kind: DeliverProposalDiff, Title: "Item 1 retry", ProjectID: "team-proj-99", TargetPath: "a.md", ProposedContent: "a-v2", ProposalID: "prop-201", State: "proposed"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.ApplyProposalDecisions("team-proj-99", []ProposalDecision{
		{ProposalID: "prop-201", Status: "applied", DecidedBy: "@alice", DecidedAt: decTime},
	})
	if err != nil {
		t.Fatal(err)
	}
	cs2Done, _ := store.GetChangeSet(cs2.ID)
	insDone, _ := store.GetInsight(insID)
	if cs2Done.Status != ChangeSetApplied || insDone.Status != InsightResolved {
		t.Fatalf("expected ChangeSetApplied & InsightResolved, got cs=%s ins=%s", cs2Done.Status, insDone.Status)
	}
	// Verify P0-7: LatestChangeSet always returns rev 2 even if rev 1 is touched!
	latest, _ := store.LatestChangeSet(solID)
	if latest.ID != cs2.ID {
		t.Fatalf("expected LatestChangeSet=%s (rev 2), got %s (rev %d)", cs2.ID, latest.ID, latest.Rev)
	}
}

func TestCUARegressions_SemanticOffRetainsActiveAndXLSXDeterminism(t *testing.T) {
	dir := t.TempDir()
	projDir := filepath.Join(dir, "proj-cua")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	promoPath := filepath.Join(projDir, "promo_copy.md")
	if err := os.WriteFile(promoPath, []byte("# 宣传稿\n\n面向政企客户，我们提供全行业第一、国家级最高水准的零故障永久保底云底座。\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := OpenStore(filepath.Join(dir, "loops.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	svc := NewService(store, func() []ProjectRef {
		return []ProjectRef{{ID: "proj-cua", Title: "政企宣发", Dir: projDir}}
	})
	svc.SetLLM(func(ctx context.Context, tier, system, prompt string, maxTokens int) (string, int, error) {
		return `{"findings":[{"severity":"high","title":"首屏文案含绝对化广告禁用词","why":"违反广告合规要求","quote":"面向政企客户，我们提供全行业第一、国家级最高水准的零故障永久保底云底座。","exact_original":"面向政企客户，我们提供全行业第一、国家级最高水准的零故障永久保底云底座。","exact_replacement":"面向政企客户，我们提供高可用多活容灾云底座。","conservative_action":"法务人工复核"}]}`, 612, nil
	})

	l, err := store.CreateLoop(Loop{
		Title:        "宣传文案合规巡检",
		Domain:       "marketing",
		Objective:    "审查对外宣传文案是否含有绝对化广告禁用词",
		SemanticMode: SemanticModeOn,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Baseline run discovers the AI semantic finding.
	rec1, err := svc.RunLoop(context.Background(), l.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if rec1.TokensUsed != 612 || !strings.Contains(rec1.Summary, "AI 语义：1 份模型核查 / 0 份命中缓存") {
		t.Fatalf("unexpected baseline semantic summary: %+v", rec1)
	}
	act1, _ := store.ListInsights(l.ID, InsightActive)
	if len(act1) != 1 || act1[0].RuleID != "ai-semantic-finding" {
		t.Fatalf("expected 1 active semantic finding, got %+v", act1)
	}
	origID := act1[0].ID

	// 2. P1-A: Turn OFF SemanticMode while keeping offending text unchanged -> MUST remain active (never falsely resolved!).
	_, err = store.UpdateLoopMeta(l.ID, func(cur *Loop) error {
		cur.SemanticMode = SemanticModeOff
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunLoop(context.Background(), l.ID, true); err != nil {
		t.Fatal(err)
	}
	actOff, _ := store.ListInsights(l.ID, InsightActive)
	resOff, _ := store.ListInsights(l.ID, InsightResolved)
	if len(actOff) != 1 || actOff[0].ID != origID || len(resOff) != 0 {
		t.Fatalf("P1-A regression: turning AI off falsely resolved unaddressed semantic finding! active=%+v resolved=%+v", actOff, resOff)
	}

	// 3. Turn SemanticMode back ON -> hits 0-Token cache and reports 0 brand-new churn!
	_, _ = store.UpdateLoopMeta(l.ID, func(cur *Loop) error {
		cur.SemanticMode = SemanticModeOn
		return nil
	})
	rec3, err := svc.RunLoop(context.Background(), l.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if rec3.TokensUsed != 0 || rec3.NewInsights != 0 || !strings.Contains(rec3.Summary, "0 份模型核查 / 1 份命中缓存") {
		t.Fatalf("expected 0-token cache hit & 0 new insights on re-enable, got %+v", rec3)
	}

	// 4. Turn SemanticMode OFF again, then actually fix promo_copy.md -> now legitimately resolves!
	_, _ = store.UpdateLoopMeta(l.ID, func(cur *Loop) error {
		cur.SemanticMode = SemanticModeOff
		return nil
	})
	if err := os.WriteFile(promoPath, []byte("# 宣传稿\n\n面向政企客户，我们提供高可用多活容灾云底座。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunLoop(context.Background(), l.ID, true); err != nil {
		t.Fatal(err)
	}
	actFixed, _ := store.ListInsights(l.ID, InsightActive)
	resFixed, _ := store.ListInsights(l.ID, InsightResolved)
	if len(actFixed) != 0 || len(resFixed) != 1 || resFixed[0].ID != origID {
		t.Fatalf("expected semantic finding to resolve once offending text was actually fixed; active=%+v resolved=%+v", actFixed, resFixed)
	}

	// 5. P1-B: Verify PatchXLSXBytes preserves original docProps/core.xml authorship/timestamps & is 100% byte-deterministic!
	wb := sheetscore.NewWorkbook("商务报价表")
	wb.Sheets[0].Name = "费率明细"
	wb.Sheets[0].Cells[sheetscore.CellCoord{Row: 0, Col: 0}] = &sheetscore.Cell{Raw: sheetscore.StrVal("企业级框架违约金日费率"), Cached: sheetscore.StrVal("企业级框架违约金日费率")}
	wb.Sheets[0].Cells[sheetscore.CellCoord{Row: 0, Col: 1}] = &sheetscore.Cell{Raw: sheetscore.StrVal("0.04 %"), Cached: sheetscore.StrVal("0.04 %")}
	baseXLSX, err := sheetscore.WriteXLSXBytes(wb)
	if err != nil {
		t.Fatal(err)
	}
	customCore := []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><dc:title>招标费率原件</dc:title><dc:creator>集团法务部</dc:creator><dcterms:created xsi:type="dcterms:W3CDTF">2026-06-01T08:00:00Z</dcterms:created><dcterms:modified xsi:type="dcterms:W3CDTF">2026-06-01T08:00:00Z</dcterms:modified></cp:coreProperties>`)
	baseWithCustomCore, err := preserveOriginalXLSXCoreProps(
		buildSingleEntryZipForTest("docProps/core.xml", customCore),
		baseXLSX,
	)
	if err != nil {
		t.Fatal(err)
	}

	edits := []StructuredEdit{{
		Op:             "write_cell",
		Sheet:          "费率明细",
		Cell:           "B1",
		ExpectOriginal: "0.04 %",
		Replacement:    "0.10 %",
	}}
	p1, err := PatchXLSXBytes(baseWithCustomCore, edits)
	if err != nil {
		t.Fatalf("PatchXLSXBytes #1: %v", err)
	}
	time.Sleep(1100 * time.Millisecond) // Cross 1-second RFC3339 boundary!
	p2, err := PatchXLSXBytes(baseWithCustomCore, edits)
	if err != nil {
		t.Fatalf("PatchXLSXBytes #2: %v", err)
	}
	if HashBytes(p1) != HashBytes(p2) {
		t.Fatalf("P1-B regression: PatchXLSXBytes is non-deterministic across 1s boundary (%s != %s)", HashBytes(p1), HashBytes(p2))
	}
	if !strings.Contains(string(readZipMemberForTest(t, p1, "docProps/core.xml")), "集团法务部") ||
		!strings.Contains(string(readZipMemberForTest(t, p1, "docProps/core.xml")), "2026-06-01T08:00:00Z") {
		t.Fatalf("P1-B regression: original docProps/core.xml metadata was overwritten: %s", readZipMemberForTest(t, p1, "docProps/core.xml"))
	}
}

func buildSingleEntryZipForTest(name string, data []byte) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create(name)
	_, _ = w.Write(data)
	_ = zw.Close()
	return buf.Bytes()
}

func readZipMemberForTest(t *testing.T, raw []byte, name string) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			var b bytes.Buffer
			_, _ = b.ReadFrom(rc)
			return b.Bytes()
		}
	}
	t.Fatalf("zip member %q not found", name)
	return nil
}
