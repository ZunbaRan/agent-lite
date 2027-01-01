package shell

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

	"github.com/egoist/mygo/ui"

	"agentlite/internal/artifact"
	"agentlite/internal/artifact/formats"
	"agentlite/internal/control"
	"agentlite/internal/loop"
	"agentlite/internal/memory"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/modules/oabridge/docscore"
	"agentlite/internal/modules/oabridge/sheetscore"
	"agentlite/internal/project"
	"agentlite/internal/serve"
	"agentlite/internal/theme"
)

func buildTestDOCXBytes(t *testing.T, paragraphs []string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeEntry := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	writeEntry("[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
</Types>`)
	writeEntry("_rels/.rels", `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
</Relationships>`)
	writeEntry("word/_rels/document.xml.rels", `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/officeDocument/2006/relationships"></Relationships>`)

	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`)
	for _, p := range paragraphs {
		sb.WriteString(`<w:p><w:r><w:t xml:space="preserve">`)
		sb.WriteString(strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(p))
		sb.WriteString(`</w:t></w:r></w:p>`)
	}
	sb.WriteString(`<w:sectPr/></w:body></w:document>`)
	writeEntry("word/document.xml", sb.String())
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestLoopsPhase2_OnDemandSemanticExtractionBrokerUIE2E verifies Feature 1 end-to-end:
// Shell.ModelBroker() -> loopsLLMFunc -> secret redaction -> Go verbatim quote + SpanHash
// hardware verification -> UI "✨ AI 语义 · 原文已核验" badge -> 0-Token SQLite cache on re-run -> Rubric toggle.
func TestLoopsPhase2_OnDemandSemanticExtractionBrokerUIE2E(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	t.Cleanup(func() { e.s.CloseModules() })

	secret := "sk-live-secret99887766554433221100"
	var brokerCalls atomic.Int32
	e.s.wikiLLM = func(_ context.Context, _, input string, _ int) (string, error) {
		brokerCalls.Add(1)
		if strings.Contains(input, secret) || !strings.Contains(input, memory.RedactedSecret) {
			t.Errorf("secret leaked to ModelBroker input: %s", input)
		}
		out := map[string]any{
			"findings": []map[string]any{
				{
					"severity":            "high",
					"title":               "对外宣传页含有绝对化广告禁用词",
					"why":                 "使用了「全网第一、国家级零故障」绝对化承诺措辞",
					"quote":               "本产品为您提供全网第一、国家级零故障的企业云底座。",
					"exact_original":      "全网第一、国家级零故障的企业云底座",
					"exact_replacement":   "高可用、多活容灾的企业级云底座",
					"conservative_action": "交市场合规专员复核后再发布",
				},
			},
		}
		b, _ := json.Marshal(out)
		return string(b), nil
	}
	_ = e.s.ModelBroker() // bind wikiLLM fallback

	proj, err := e.s.mem.CreateProjectSpace("proj-mkt-copy", "官网宣发物料库", "general", "市场文案")
	if err != nil {
		t.Fatal(err)
	}
	projDir := filepath.Join(e.s.mem.Root(), "projects", proj.ID)
	_ = os.WriteFile(filepath.Join(projDir, "hero_banner.md"), []byte("# 2027 旗舰版发布\n\n本产品为您提供全网第一、国家级零故障的企业云底座。\n测试密钥："+secret+"\n"), 0o600)

	e.s.openModuleBoardPage(loopsModuleID, loopsPageID)
	settle(ct)

	// Open "新建 Loop" modal -> verify AI semantic extraction toggle is rendered
	if err := ct.Click("新建 Loop"); err != nil {
		t.Fatalf("click 新建 Loop: %v", err)
	}
	settle(ct)
	modalTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(modalTxt, "✨ 按需 AI 语义审查（仅变更文件调用 Flash）") {
		t.Fatalf("Add Loop modal missing semantic toggle; got: %s", modalTxt)
	}

	st := e.s.loopsState()
	e.s.setStr("loops:add:prompt", &st.addPromptDraft, "审查所有对外宣传文案是否含有绝对化广告违禁词")
	if err := ct.Click("自动生成并体检"); err != nil {
		t.Fatalf("click 自动生成并体检: %v", err)
	}
	settle(ct)

	if brokerCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 ModelBroker Flash call on baseline semantic run, got %d", brokerCalls.Load())
	}
	detTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"✨ AI 语义 · 原文已核验", "对外宣传页含有绝对化广告禁用词"} {
		if !strings.Contains(detTxt, want) {
			t.Fatalf("Loop detail missing %q; got: %s", want, detTxt)
		}
	}

	// Re-run without editing files -> MUST hit semantic_cache (0 new broker calls)!
	if err := ct.Click("立即巡检"); err != nil {
		t.Fatalf("click 立即巡检: %v", err)
	}
	settle(ct)
	if brokerCalls.Load() != 1 {
		t.Fatalf("expected 0 additional ModelBroker calls on unchanged re-run, got total=%d", brokerCalls.Load())
	}

	// Open RUBRIC.md tab -> verify semantic mode bar & toggle off
	if err := ct.Click("评审规则 (RUBRIC.md)"); err != nil {
		t.Fatalf("click RUBRIC.md tab: %v", err)
	}
	settle(ct)
	rubTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(rubTxt, "✨ 按需 AI 语义审查：已开启") {
		t.Fatalf("RUBRIC tab missing semantic status bar; got: %s", rubTxt)
	}
	if err := ct.Click("关闭 AI 语义审查"); err != nil {
		t.Fatalf("click 关闭 AI 语义审查: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "✨ 按需 AI 语义审查：未开启") {
		t.Fatalf("expected semantic toggle to turn off")
	}
}

// TestLoopsPhase2_StudioAndOfficeCandidateBannerPromotionE2E verifies Feature 2 end-to-end:
// Loops detects cross-format conflicts across .docx, Studio Docs, and Studio Sheets,
// stages non-destructive candidates, renders the top candidate banner inside both
// Artifacts Studio and ArtifactViewer, previews diff, and promotes via CAS to resolve insights.
func TestLoopsPhase2_StudioAndOfficeCandidateBannerPromotionE2E(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	artSvc, err := artifact.Open(filepath.Join(t.TempDir(), "art-store"))
	if err != nil {
		t.Fatal(err)
	}
	defer artSvc.Close()
	e.s.SetArtifactService(artSvc)
	t.Cleanup(func() { e.s.CloseModules() })

	// Project 1: Canonical pricing standard (0.10 %)
	pStd, err := e.s.mem.CreateProjectSpace("aa-proj-std-norm", "集团标准商务规范", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	pStdDir := filepath.Join(e.s.mem.Root(), "projects", pStd.ID)
	_ = os.WriteFile(filepath.Join(pStdDir, "norm.md"), []byte("# 集团标准规范\n企业级框架违约金日费率：0.10 %\n"), 0o600)

	// Project 2: Contains a .docx Word contract (0.05 %), a Studio Docs workspace (0.02 %), and a Studio Sheets workspace (0.03 %)
	pBiz, err := e.s.mem.CreateProjectSpace("proj-biz-exec", "政企交付执行库", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	pBizDir := filepath.Join(e.s.mem.Root(), "projects", pBiz.ID)

	docxPath := filepath.Join(pBizDir, "client_contract.docx")
	if err := os.WriteFile(docxPath, buildTestDOCXBytes(t, []string{
		"政企采购主协议",
		"第一条 企业级框架违约金日费率：0.05 %",
	}), 0o644); err != nil {
		t.Fatal(err)
	}

	studioDocsRoot := filepath.Join(pBizDir, "quote-studio-docs")
	if err := docscore.Scaffold(studioDocsRoot, "政企报价云文档"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.ArtifactStudioServer().AgentDocWrite(studioDocsRoot, "main", "正文", "# 政企报价方案\n\n企业级框架违约金日费率：0.02 %\n"); err != nil {
		t.Fatal(err)
	}

	studioSheetsRoot := filepath.Join(pBizDir, "rate-studio-sheets")
	if err := sheetscore.Scaffold(studioSheetsRoot, "费率测算工作簿"); err != nil {
		t.Fatal(err)
	}
	wb := sheetscore.NewWorkbook("费率测算工作簿")
	sh := wb.Sheets[0]
	sh.Cells[sheetscore.CellCoord{Row: 0, Col: 0}] = &sheetscore.Cell{Raw: sheetscore.StrVal("参数项"), Cached: sheetscore.StrVal("参数项")}
	sh.Cells[sheetscore.CellCoord{Row: 0, Col: 1}] = &sheetscore.Cell{Raw: sheetscore.StrVal("当前值"), Cached: sheetscore.StrVal("当前值")}
	sh.Cells[sheetscore.CellCoord{Row: 1, Col: 0}] = &sheetscore.Cell{Raw: sheetscore.StrVal("企业级框架违约金日费率"), Cached: sheetscore.StrVal("企业级框架违约金日费率")}
	sh.Cells[sheetscore.CellCoord{Row: 1, Col: 1}] = &sheetscore.Cell{Raw: sheetscore.StrVal("0.03 %"), Cached: sheetscore.StrVal("0.03 %")}
	wb.Recalculate()
	if err := sheetscore.WriteXLSXFile(filepath.Join(studioSheetsRoot, "workbook.xlsx"), wb); err != nil {
		t.Fatal(err)
	}

	// Run KB consistency Loop across projects
	svc := e.s.LoopsService()
	pk := loop.BuiltinLoopPacks()[0]
	tpl := pk.Spec.Templates[0]
	createdLoop, err := svc.Store().CreateLoop(loop.Loop{
		PackID:         pk.ID,
		TemplateID:     tpl.ID,
		Title:          tpl.Title,
		Domain:         pk.Spec.Domain,
		Objective:      tpl.Objective,
		SchedulePreset: "manual",
		SemanticMode:   loop.SemanticModeOff,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunLoop(context.Background(), createdLoop.ID, true); err != nil {
		t.Fatalf("RunLoop: %v", err)
	}

	insights, err := svc.Store().ListInsights(createdLoop.ID, loop.InsightActive)
	if err != nil || len(insights) < 3 {
		t.Fatalf("expected >= 3 cross-format conflict insights (.docx, Studio Docs, Studio Sheets), got %d (err=%v): %+v", len(insights), err, insights)
	}

	var docxIns, docsIns, sheetsIns loop.Insight
	for _, ins := range insights {
		for _, ev := range ins.Evidence {
			switch {
			case strings.HasSuffix(ev.Path, "client_contract.docx"):
				docxIns = ins
			case strings.Contains(ev.Path, "quote-studio-docs"):
				docsIns = ins
			case strings.Contains(ev.Path, "rate-studio-sheets"):
				sheetsIns = ins
			}
		}
	}
	if docxIns.ID == "" || docsIns.ID == "" || sheetsIns.ID == "" {
		t.Fatalf("missing target insights: docx=%q docs=%q sheets=%q", docxIns.ID, docsIns.ID, sheetsIns.ID)
	}

	// 1. Stage Studio Docs candidate -> open Studio Board -> verify candidate banner + diff preview + 1-click promote!
	csDocs, err := svc.StartSolution(docsIns.Solutions[0].ID)
	if err != nil {
		t.Fatalf("StartSolution(Studio Docs): %v", err)
	}
	e.s.StageChangeSetCandidates(csDocs)
	e.s.bumpLoopsRevOnUI()

	if _, err := e.s.ArtifactStudioServer().Open(oabridge.OpenRequest{Root: studioDocsRoot}); err != nil {
		t.Fatal(err)
	}
	stStudio := e.s.studioState()
	stStudio.mu.Lock()
	stStudio.boardRoot = studioDocsRoot
	stStudio.boardDetailOpen = true
	stStudio.boardGalleryForced = false
	stStudio.mu.Unlock()
	e.s.openModuleBoardPage(artifactStudioModuleID, artifactStudioPageID)
	settle(ct)

	studioTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(studioTxt, "来自 Loops 的待审候选修订") || !strings.Contains(studioTxt, "采纳并晋升") {
		t.Fatalf("Studio Docs top bar missing Loops candidate banner; got: %s", studioTxt)
	}
	if err := ct.Click("预览差异"); err != nil {
		t.Fatalf("click 预览差异 in Studio banner: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "+ 企业级框架违约金日费率：0.10 %") {
		t.Fatalf("expected inline diff preview under Studio banner")
	}
	if err := ct.Click("采纳并晋升"); err != nil {
		t.Fatalf("click 采纳并晋升 in Studio Docs banner: %v", err)
	}
	settle(ct)

	updatedDocMD, _ := os.ReadFile(filepath.Join(studioDocsRoot, "project", "pages", "main.md"))
	if !strings.Contains(string(updatedDocMD), "0.10 %") {
		t.Fatalf("Studio Docs page not updated after promotion: %s", string(updatedDocMD))
	}
	docsInsAfter, _ := svc.Store().GetInsight(docsIns.ID)
	if docsInsAfter.Status != loop.InsightResolved {
		t.Fatalf("expected Studio Docs insight marked resolved after banner promotion, got %s", docsInsAfter.Status)
	}

	// 2. Stage Studio Sheets candidate -> open Studio Sheets -> click 采纳并晋升 -> verify workbook.xlsx updated & insight resolved!
	csSheets, err := svc.StartSolution(sheetsIns.Solutions[0].ID)
	if err != nil {
		t.Fatalf("StartSolution(Studio Sheets): %v", err)
	}
	e.s.StageChangeSetCandidates(csSheets)
	e.s.bumpLoopsRevOnUI()

	if _, err := e.s.ArtifactStudioServer().Open(oabridge.OpenRequest{Root: studioSheetsRoot}); err != nil {
		t.Fatal(err)
	}
	stStudio.mu.Lock()
	stStudio.boardRoot = studioSheetsRoot
	stStudio.boardDetailOpen = true
	stStudio.mu.Unlock()
	e.s.invalidate()
	settle(ct)

	if !strings.Contains(strings.Join(ct.Texts(), " | "), "来自 Loops 的待审候选修订") {
		t.Fatalf("Studio Sheets top bar missing Loops candidate banner; got: %s", strings.Join(ct.Texts(), " | "))
	}
	if err := ct.Click("采纳并晋升"); err != nil {
		t.Fatalf("click 采纳并晋升 in Studio Sheets banner: %v", err)
	}
	settle(ct)
	wbUpdated, err := sheetscore.ReadXLSXFile(filepath.Join(studioSheetsRoot, "workbook.xlsx"))
	if err != nil {
		t.Fatal(err)
	}
	cellVal := wbUpdated.Sheets[0].Cells[sheetscore.CellCoord{Row: 1, Col: 1}].EffectiveValue().RawString()
	if !strings.Contains(cellVal, "0.10") {
		t.Fatalf("expected Studio Sheets cell B2 updated to 0.10 %%, got %q", cellVal)
	}
	sheetsInsAfter, _ := svc.Store().GetInsight(sheetsIns.ID)
	if sheetsInsAfter.Status != loop.InsightResolved {
		t.Fatalf("expected Studio Sheets insight marked resolved, got %s", sheetsInsAfter.Status)
	}

	// 3. Stage Word .docx candidate -> verify working file on disk is untouched before promotion -> promote via PromoteLoopCandidate!
	csDocx, err := svc.StartSolution(docxIns.Solutions[0].ID)
	if err != nil {
		t.Fatalf("StartSolution(.docx): %v", err)
	}
	e.s.StageChangeSetCandidates(csDocx)
	e.s.bumpLoopsRevOnUI()

	rawBefore, _ := os.ReadFile(docxPath)
	parsedBefore, _ := formats.ParseDOCX(rawBefore)
	if !strings.Contains(parsedBefore.Text, "0.05 %") {
		t.Fatalf("staging .docx candidate must NOT mutate working file on disk before user promotion")
	}

	candsDocx := e.s.pendingLoopCandidatesForTarget(docxPath)
	if len(candsDocx) != 1 {
		t.Fatalf("expected 1 pending .docx candidate for %s, got %+v", docxPath, candsDocx)
	}
	if err := e.s.PromoteLoopCandidate(candsDocx[0].ID); err != nil {
		t.Fatalf("PromoteLoopCandidate(.docx): %v", err)
	}
	rawAfter, _ := os.ReadFile(docxPath)
	parsedAfter, derr := formats.ParseDOCX(rawAfter)
	if derr != nil || !strings.Contains(parsedAfter.Text, "0.10 %") {
		t.Fatalf("promoted .docx missing 0.10 %%: err=%v text=%q", derr, parsedAfter.Text)
	}
	docxInsAfter, _ := svc.Store().GetInsight(docxIns.ID)
	if docxInsAfter.Status != loop.InsightResolved {
		t.Fatalf("expected .docx insight marked resolved after promotion, got %s", docxInsAfter.Status)
	}
}

// TestLoopsPhase2_TeamProposalApprovalAndRejectionWriteBackE2E verifies Feature 3 end-to-end
// against a real running Agent Lite Team Server (`serve.Server`) with two desktop Shells:
// Viewer submits #prop-1 from Loops -> Owner rejects -> Viewer sees "状态：提案已被驳回" & re-proposes #prop-2 ->
// Owner approves -> Viewer's Loop ChangeSet & Insight automatically transition to Applied & Resolved!
func TestLoopsPhase2_TeamProposalApprovalAndRejectionWriteBackE2E(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	ctx := context.Background()

	// 1. Start standalone Team Server & connect Owner Shell
	srv, bootCode := startStandaloneTestServer(t, "TeamOps")

	ownerEnv, _ := newConsoleViewsTestEnv(t)
	t.Cleanup(func() { ownerEnv.s.CloseModules() })
	useTestTeamServer(t, ownerEnv.s)
	ownerEnv.s.team.inline = true
	ownerDev, _ := ownerEnv.s.teamCore()
	if _, err := ownerDev.ServerJoin(ctx, control.ServerJoinRequest{
		URL:         srv.LocalURL(),
		Code:        bootCode,
		DisplayName: "Alice Owner",
		Handle:      "alice",
	}); err != nil {
		t.Fatalf("owner ServerJoin: %v", err)
	}

	// Create viewer invite & connect Viewer Shell
	inv, err := srv.CreateInvite(serve.InviteRequest{Role: "member"})
	if err != nil {
		t.Fatalf("CreateInvite(member): %v", err)
	}
	viewerEnv, viewerCT := newConsoleViewsTestEnv(t)
	t.Cleanup(func() { viewerEnv.s.CloseModules() })
	useTestTeamServer(t, viewerEnv.s)
	viewerEnv.s.team.inline = true
	viewerDev, _ := viewerEnv.s.teamCore()
	viewerJoined, err := viewerDev.ServerJoin(ctx, control.ServerJoinRequest{
		URL:         srv.LocalURL(),
		Code:        inv.Code,
		DisplayName: "Bob Viewer",
		Handle:      "bob",
	})
	if err != nil {
		t.Fatalf("viewer ServerJoin: %v", err)
	}

	// 2. Owner creates a project with sla.md ("核心故障响应时限：8 小时"), publishes to Team Server, and adds Bob as RoleViewer
	localShared, err := ownerEnv.s.mem.CreateProjectSpace("shared-sla", "客户服务共同规范", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	localSharedDir := filepath.Join(ownerEnv.s.mem.Root(), "projects", localShared.ID)
	_ = os.WriteFile(filepath.Join(localSharedDir, "sla.md"), []byte("# 共同服务规范\n\n核心故障响应时限：8 小时\n"), 0o600)

	ownerTeam := ownerEnv.s.teamProjects()
	pubInfo, err := ownerTeam.PublishToHost(ctx, "", localShared.ID)
	if err != nil {
		t.Fatalf("PublishToHost: %v", err)
	}
	teamProjID := pubInfo.ID
	if _, err := ownerTeam.SetMember(ctx, teamProjID, viewerJoined.UID, project.RoleViewer); err != nil {
		t.Fatalf("SetMember(viewer): %v", err)
	}

	// 3. Viewer joins the Team Project replica (read-only viewer!) + creates a local SOP project ("核心故障响应时限：2 小时")
	viewerTeam := viewerEnv.s.teamProjects()
	if _, err := viewerTeam.JoinOnHost(ctx, "", teamProjID); err != nil {
		t.Fatalf("viewer JoinOnHost: %v", err)
	}
	localNorm, err := viewerEnv.s.mem.CreateProjectSpace("aa-local-norm", "最新SLA总纲", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(viewerEnv.s.mem.Root(), "projects", localNorm.ID, "master_sla.md"), []byte("# 最新SLA总纲\n\n核心故障响应时限：2 小时\n"), 0o600)

	// 4. Viewer runs Loops -> finds SLA conflict -> stages Option A targeting read-only teamProjID/sla.md -> submits Proposal #1!
	vSvc := viewerEnv.s.LoopsService()
	vLoop, err := vSvc.Store().CreateLoop(loop.Loop{
		Title:          "跨项目 SLA 口径核查",
		Domain:         "kb",
		Objective:      "核查所有本地与团队项目的 SLA 时限冲突",
		SchedulePreset: "manual",
		SemanticMode:   loop.SemanticModeOff,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vSvc.RunLoop(ctx, vLoop.ID, true); err != nil {
		t.Fatalf("viewer RunLoop: %v", err)
	}
	vInsights, err := vSvc.Store().ListInsights(vLoop.ID, loop.InsightActive)
	if err != nil || len(vInsights) != 1 {
		t.Fatalf("expected 1 cross-project SLA insight on viewer, got %d (err=%v)", len(vInsights), err)
	}
	ins := vInsights[0]
	// Pick whichever solution targets teamProjID
	targetSol := ins.Solutions[0]
	if targetSol.TargetProjectID != teamProjID && len(ins.Solutions) > 1 && ins.Solutions[1].TargetProjectID == teamProjID {
		targetSol = ins.Solutions[1]
	}
	cs1, err := vSvc.StartSolution(targetSol.ID)
	if err != nil {
		t.Fatalf("StartSolution: %v", err)
	}
	if err := viewerEnv.s.ApplyOrProposeChangeSet(cs1.ID); err != nil {
		t.Fatalf("ApplyOrProposeChangeSet(viewer -> proposal): %v", err)
	}
	cs1After, _ := vSvc.Store().GetChangeSet(cs1.ID)
	if cs1After.Status != loop.ChangeSetProposed || len(cs1After.Items) == 0 || cs1After.Items[0].ProposalID == "" {
		t.Fatalf("expected ChangeSetProposed with ProposalID, got %+v", cs1After)
	}
	prop1ID := cs1After.Items[0].ProposalID

	// 5. Round 1: Owner REJECTS #prop-1 on Team Server -> Viewer reconciles -> status becomes proposal_rejected & insight stays active!
	if _, err := ownerTeam.All().DecideProposal(ctx, teamProjID, prop1ID, project.DecisionReject); err != nil {
		t.Fatalf("owner DecideProposal(reject): %v", err)
	}
	viewerEnv.s.KickLoopProposalSync(teamProjID)

	cs1Rej, _ := vSvc.Store().GetChangeSet(cs1.ID)
	if cs1Rej.Status != loop.ChangeSetRejected || cs1Rej.Items[0].State != "rejected" || !strings.Contains(cs1Rej.Items[0].DecidedBy, "alice") {
		t.Fatalf("expected ChangeSetRejected decided by @alice, got %+v", cs1Rej)
	}
	insStillActive, _ := vSvc.Store().GetInsight(ins.ID)
	if insStillActive.Status != loop.InsightActive {
		t.Fatalf("expected insight to stay active after proposal rejection, got %s", insStillActive.Status)
	}

	// Verify UI renders rejection banner & "基于最新版重新生成提案" button
	viewerEnv.s.loopsState().setActiveIDs(vLoop.ID, ins.ID)
	viewerEnv.s.openModuleBoardPage(loopsModuleID, loopsPageID)
	viewerEnv.s.bumpLoopsRevOnUI()
	settle(viewerCT)
	rejUITxt := strings.Join(viewerCT.Texts(), " | ")
	for _, want := range []string{"状态：提案已被驳回", "基于最新版重新生成提案", "被驳回"} {
		if !strings.Contains(rejUITxt, want) {
			t.Fatalf("Loops rejection UI missing %q; got: %s", want, rejUITxt)
		}
	}

	// 6. Round 2: Viewer clicks "基于最新版重新生成提案" -> submits #prop-2 -> Owner APPROVES -> Loop insight resolves!
	if err := viewerCT.Click("基于最新版重新生成提案"); err != nil {
		t.Fatalf("click 基于最新版重新生成提案: %v", err)
	}
	settle(viewerCT)
	cs2, err := vSvc.Store().LatestChangeSet(targetSol.ID)
	if err != nil || cs2.Rev != 2 || cs2.Status != loop.ChangeSetInReview {
		t.Fatalf("expected rev 2 in_review ChangeSet, got err=%v cs=%+v", err, cs2)
	}
	if err := viewerEnv.s.ApplyOrProposeChangeSet(cs2.ID); err != nil {
		t.Fatalf("ApplyOrProposeChangeSet(rev 2): %v", err)
	}
	cs2Prop, _ := vSvc.Store().GetChangeSet(cs2.ID)
	prop2ID := cs2Prop.Items[0].ProposalID
	if prop2ID == "" || prop2ID == prop1ID {
		t.Fatalf("expected distinct prop2ID, got %q (prop1=%q)", prop2ID, prop1ID)
	}

	if _, err := ownerTeam.All().DecideProposal(ctx, teamProjID, prop2ID, project.DecisionApply); err != nil {
		t.Fatalf("owner DecideProposal(apply): %v", err)
	}
	viewerEnv.s.KickLoopProposalSync(teamProjID)

	cs2Done, _ := vSvc.Store().GetChangeSet(cs2.ID)
	insResolved, _ := vSvc.Store().GetInsight(ins.ID)
	if cs2Done.Status != loop.ChangeSetApplied || insResolved.Status != loop.InsightResolved {
		t.Fatalf("expected ChangeSetApplied & InsightResolved after owner approval, got cs=%s ins=%s", cs2Done.Status, insResolved.Status)
	}
}

func TestLoopsCUARegressions_DeleteSnapshotXLSXSingleCandidateAndFloatingCardModals(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	artSvc, err := artifact.Open(filepath.Join(t.TempDir(), "art-store"))
	if err != nil {
		t.Fatal(err)
	}
	defer artSvc.Close()
	e.s.SetArtifactService(artSvc)
	t.Cleanup(func() { e.s.CloseModules() })

	pStd, err := e.s.mem.CreateProjectSpace("aa-std-cua", "集团基准费率库", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	pBiz, err := e.s.mem.CreateProjectSpace("bb-biz-cua", "项目投标执行库", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	pStdDir := filepath.Join(e.s.mem.Root(), "projects", pStd.ID)
	pBizDir := filepath.Join(e.s.mem.Root(), "projects", pBiz.ID)
	if err := os.WriteFile(filepath.Join(pStdDir, "std_rate.md"), []byte("# 集团标准\n\n企业级框架违约金日费率：0.10 %\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Standalone .xlsx file + Studio Sheets workspace
	wb := sheetscore.NewWorkbook("投标报价单")
	wb.Sheets[0].Name = "费率明细"
	wb.Sheets[0].Cells[sheetscore.CellCoord{Row: 0, Col: 0}] = &sheetscore.Cell{Raw: sheetscore.StrVal("参数项"), Cached: sheetscore.StrVal("参数项")}
	wb.Sheets[0].Cells[sheetscore.CellCoord{Row: 0, Col: 1}] = &sheetscore.Cell{Raw: sheetscore.StrVal("当前值"), Cached: sheetscore.StrVal("当前值")}
	wb.Sheets[0].Cells[sheetscore.CellCoord{Row: 1, Col: 0}] = &sheetscore.Cell{Raw: sheetscore.StrVal("企业级框架违约金日费率"), Cached: sheetscore.StrVal("企业级框架违约金日费率")}
	wb.Sheets[0].Cells[sheetscore.CellCoord{Row: 1, Col: 1}] = &sheetscore.Cell{Raw: sheetscore.StrVal("0.04 %"), Cached: sheetscore.StrVal("0.04 %")}
	xlsxPath := filepath.Join(pBizDir, "tender_rates.xlsx")
	if err := sheetscore.WriteXLSXFile(xlsxPath, wb); err != nil {
		t.Fatal(err)
	}

	studioSheetsRoot := filepath.Join(pBizDir, "rates-sheets")
	if err := sheetscore.Scaffold(studioSheetsRoot, "政企云费率测算"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.ArtifactStudioServer().AgentSheetUpdate(studioSheetsRoot, map[string]any{
		"edits": []any{map[string]any{
			"kind":    "writeCells",
			"sheet":   "Sheet1",
			"topLeft": "A1",
			"values": [][]any{
				{"参数项", "当前值"},
				{"企业级框架违约金日费率", "0.03 %"},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	svc := e.s.LoopsService()
	created, err := svc.Store().CreateLoop(loop.Loop{
		Title:          "费率口径闭环巡检",
		Icon:           "⚖️",
		Domain:         "legal",
		Objective:      "核查跨项目费率冲突",
		SchedulePreset: "manual",
		SemanticMode:   loop.SemanticModeOff,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RunLoop(context.Background(), created.ID, true); err != nil {
		t.Fatal(err)
	}
	e.s.bumpLoopsRevOnUI()

	insights, err := svc.Store().ListInsights(created.ID, loop.InsightActive)
	if err != nil {
		t.Fatal(err)
	}
	var xlsxIns, studioIns *loop.Insight
	for i := range insights {
		for _, ev := range insights[i].Evidence {
			if strings.Contains(ev.Path, "tender_rates.xlsx") {
				xlsxIns = &insights[i]
			}
			if strings.Contains(filepath.ToSlash(ev.Path), "rates-sheets/workbook.xlsx") {
				studioIns = &insights[i]
			}
		}
	}
	if xlsxIns == nil || studioIns == nil {
		t.Fatalf("expected both standalone xlsx & studio sheets conflict insights; got %+v", insights)
	}

	// 2. P1-B: Stage .xlsx candidate -> wait >1s -> ApplyOrProposeChangeSet -> MUST promote v2 directly (zero stale v2 + v3 duplicate)!
	csXLSX, err := svc.StartSolution(xlsxIns.Solutions[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	e.s.StageChangeSetCandidates(csXLSX)
	candBefore, err := svc.Store().GetLoopCandidateByItem(csXLSX.Items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if err := e.s.ApplyOrProposeChangeSet(csXLSX.ID); err != nil {
		t.Fatalf("ApplyOrProposeChangeSet(.xlsx): %v", err)
	}
	candAfter, _ := svc.Store().GetLoopCandidate(candBefore.ID)
	if candAfter.State != loop.CandidateStatePromoted || candAfter.RevisionID != candBefore.RevisionID {
		t.Fatalf("P1-B regression: staged candidate revision was replaced instead of promoted directly! before=%+v after=%+v", candBefore, candAfter)
	}
	allCands, _ := e.s.artifactSvc.ListCandidates(candBefore.ArtifactID, "")
	if len(allCands) != 1 || allCands[0].Status != "promoted" {
		t.Fatalf("P1-B regression: expected exactly 1 promoted candidate revision (v2), got %+v", allCands)
	}
	versions, _ := e.s.artifactSvc.Versions(candBefore.ArtifactID)
	if len(versions) != 2 {
		t.Fatalf("P1-B regression: expected exactly 2 versions (v1, v2), got %d (%+v)", len(versions), versions)
	}

	// 3. P2-6 & Studio Back Nav: Open Studio Sheets from Loops -> Promote -> verify result_hash matches disk & Console Back returns to Loops!
	e.s.loopsState().setActiveIDs(created.ID, studioIns.ID)
	e.s.openModuleBoardPage(loopsModuleID, loopsPageID)
	settle(ct)

	csStudio, err := svc.StartSolution(studioIns.Solutions[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.OpenChangeItemInPreviewOrStudio(csStudio, csStudio.Items[0]); err != nil {
		t.Fatalf("OpenChangeItemInPreviewOrStudio: %v", err)
	}
	settle(ct)
	// Verify Studio Sheets URL carries al_cell=Sheet1!B2 automatic cell focus parameter!
	if !strings.Contains(strings.Join(ct.Texts(), " "), "al_cell=Sheet1%21B2") {
		t.Fatalf("expected Studio Sheets view URL to auto-focus conflicting cell Sheet1!B2; texts=%v", ct.Texts())
	}
	if err := ct.Click("采纳并晋升"); err != nil {
		t.Fatalf("click 采纳并晋升 in Studio: %v", err)
	}
	settle(ct)

	// Verify Studio post-promotion banner offers direct "返回 Loops ↗" AND result_hash matches final workbook.xlsx!
	if !ct.HasText("返回 Loops ↗") {
		t.Fatalf("expected post-promotion '返回 Loops ↗' banner in Studio; got: %v", ct.Texts())
	}
	studioCand, err := svc.Store().GetLoopCandidateByItem(csStudio.Items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	diskWB, _ := os.ReadFile(filepath.Join(studioSheetsRoot, "workbook.xlsx"))
	if studioCand.ResultHash != loop.HashBytes(diskWB) {
		t.Fatalf("P2-6 regression: Studio Sheets result_hash (%s) != final workbook.xlsx hash (%s)", studioCand.ResultHash, loop.HashBytes(diskWB))
	}
	// Verify Console Back pops straight back to Loops (NOT Chat)!
	e.s.leaveConsoleBack()
	settle(ct)
	if e.s.console.view != cViewModulePage || e.s.console.activeModuleID != loopsModuleID {
		t.Fatalf("expected leaveConsoleBack from Studio to return to Loops, got view=%s mod=%s", e.s.console.view, e.s.console.activeModuleID)
	}

	// 4. P2-1 & P2-2 & Card Titlebar: Tear out 400x640 Loops floating card -> verify no "Loops › Loops", metric modal opens on card (not Board), and create modal keeps submit button!
	sid := "module:" + loopsModuleID + "/" + loopsPageID
	if _, err := e.s.TearOutSurface(sid); err != nil {
		t.Fatalf("TearOutSurface(loops): %v", err)
	}
	f := e.s.frags.byID(SurfaceFragmentID(sid))
	if f == nil {
		t.Fatal("missing torn-out Loops fragment")
	}
	card := ui.NewTester(f.view, 400, 640)
	settle(card)
	settle(ct)

	// Verify card path has only 1 "Loops" crumb (no duplicate "Loops › Loops")
	if len(f.cardPath()) != 1 || f.cardPath()[0].title != "Loops" {
		t.Fatalf("expected single 'Loops' breadcrumb on torn-out card, got %+v", f.cardPath())
	}

	// Navigate to Loop detail on card and click "+ 添加指标" -> MUST appear on card, NEVER on main Board!
	e.s.newLoopsNav(spatialScope{s: e.s, f: f, compact: true}, false).navigate(created.ID, "")
	e.s.touchLoopsUI()
	settle(card)
	if err := card.Click("+ 添加指标"); err != nil {
		t.Fatalf("click + 添加指标 on floating card: %v", err)
	}
	settle(card)
	settle(ct)
	if !card.HasText("新增确定性业务指标") {
		t.Fatalf("P2-1 regression: metric modal did not open on floating card! card texts: %v", card.Texts())
	}
	if ct.HasText("新增确定性业务指标") {
		t.Fatalf("P2-1 regression: metric modal leaked onto main Console Board!")
	}
	_ = card.Click("取消")
	settle(card)

	// Open "+ 新建" on 400x640 card and expand "指定项目组合" -> submit button stays mounted in modal ScrollView!
	if err := card.Click("+ 新建"); err != nil {
		t.Fatalf("click + 新建 on floating card: %v", err)
	}
	settle(card)
	if err := card.Click("指定项目组合"); err != nil {
		t.Fatalf("click 指定项目组合 on floating card: %v", err)
	}
	settle(card)
	if !card.HasText("自动生成并体检") {
		t.Fatalf("P2-2 regression: create modal missing submit action on 400x640 card")
	}
	_ = card.Click("取消")
	settle(card)
	_ = e.s.DockSurfaceToBoard(sid)
	settle(ct)

	// 5. P1-C: Delete Loop via UI -> deleted card MUST disappear immediately without stale snapshot; delete project -> project count updates immediately!
	e.s.loopsState().setActiveIDs(created.ID, "")
	e.s.openModuleBoardPage(loopsModuleID, loopsPageID)
	settle(ct)
	if err := ct.Click("删除"); err != nil {
		t.Fatalf("click 删除: %v", err)
	}
	settle(ct)
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("click 确认删除: %v", err)
	}
	settle(ct)
	if ct.HasText("费率口径闭环巡检") {
		t.Fatalf("P1-C regression: deleted Loop card lingered in UI after DeleteLoop! texts=%v", ct.Texts())
	}

	// Remove pBiz directory/project from memory store and verify Loops zero-state immediately reflects 1 project instead of stale 2!
	_, _ = e.s.mem.PurgeProject(pBiz.ID, e.s.sessDB)
	e.s.invalidate()
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " "), "可访问的 1 个项目") {
		t.Fatalf("P1-C regression: Loops project count stayed stale after project deletion! texts=%v", ct.Texts())
	}
}

func TestLoopsScopeCoupledDefaultsAndSemanticHardOff(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	t.Cleanup(func() { e.s.CloseModules() })

	var brokerCalls atomic.Int32
	e.s.wikiLLM = func(_ context.Context, _, _ string, _ int) (string, error) {
		brokerCalls.Add(1)
		return `{"findings":[]}`, nil
	}
	_ = e.s.ModelBroker()

	pA, err := e.s.mem.CreateProjectSpace("proj-a", "营销中心", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	pB, err := e.s.mem.CreateProjectSpace("proj-b", "法务中心", "general", "")
	if err != nil {
		t.Fatal(err)
	}
	pVault, err := e.s.mem.CreateProjectSpace("proj-v", "高管私密金库", "vault", "")
	if err != nil {
		t.Fatal(err)
	}
	_ = e.s.bizSetProjectScope(pVault.ID, "vault")
	_ = os.WriteFile(filepath.Join(e.s.mem.Root(), "projects", pA.ID, "copy.md"), []byte("# 宣传稿\n普通功能介绍正文。\n"), 0o600)
	_ = os.WriteFile(filepath.Join(e.s.mem.Root(), "projects", pB.ID, "contract.md"), []byte("# 合同\n普通服务协议正文。\n"), 0o600)

	e.s.openModuleBoardPage(loopsModuleID, loopsPageID)
	settle(ct)

	// 1. Multi-project unfiltered dashboard: Scope=All, Schedule=workday_morning, Semantic=OFF (0 Token)
	if err := ct.Click("新建 Loop"); err != nil {
		t.Fatalf("click 新建 Loop: %v", err)
	}
	settle(ct)
	st := e.s.loopsState()
	if !st.addScopeAll || st.addSchedulePreset != "workday_morning" {
		t.Fatalf("expected Scope=All & workday_morning, got scopeAll=%v sched=%q", st.addScopeAll, st.addSchedulePreset)
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "默认跨全部项目仅运行本地确定性规则（0 Token）") {
		t.Fatalf("expected all-project default semantic mode OFF caption; got: %v", ct.Texts())
	}

	// Verify inline scope-consent question appears when typing a free-form goal on untouched All Projects (>1 projects)
	e.s.setStr("loops:add:prompt", &st.addPromptDraft, "审查 pricing 与营销稿合规性")
	if err := ct.Click("自动生成并体检"); err != nil {
		t.Fatalf("click 自动生成并体检: %v", err)
	}
	settle(ct)
	if !ct.HasText("选择项目并启用 AI（推荐）") {
		t.Fatalf("expected inline scope-consent question before creating untouched all-project loop; got: %v", ct.Texts())
	}
	// Also verify "pricing" does NOT misroute to engineering code pack ("ci" word-boundary fix)
	pricingDraft, _ := loop.SynthesizeCustomLoopFromPrompt("Check pricing consistency across sales sheets")
	if pricingDraft.PackID == "loop-pack-code" {
		t.Fatalf("pricing prompt falsely matched 'ci' into loop-pack-code!")
	}

	// Mutate controls + type draft -> Cancel -> Reopen: controls reset cleanly, typed prompt draft preserved!
	_ = ct.Click("仅手动")
	_ = ct.Click("✨ 按需 AI 语义审查（仅变更文件调用 Flash）")
	e.s.setStr("loops:add:prompt", &st.addPromptDraft, "审查营销稿合规性")
	_ = ct.Click("取消")
	settle(ct)

	// 2. Filter dashboard to Project A -> Open modal -> pre-scoped to Project A & Semantic=ON!
	st.filterProjectID = pA.ID
	if err := ct.Click("新建 Loop"); err != nil {
		t.Fatalf("click 新建 Loop (filtered): %v", err)
	}
	settle(ct)
	if st.addScopeAll || !st.addSelectedProjs[pA.ID] || st.addSchedulePreset != "workday_morning" {
		t.Fatalf("expected preselected pA & reset workday_morning, got scopeAll=%v sel=%+v sched=%q",
			st.addScopeAll, st.addSelectedProjs, st.addSchedulePreset)
	}
	if gotPrompt := e.s.strSig("loops:add:prompt", &st.addPromptDraft).Peek(); gotPrompt != "审查营销稿合规性" {
		t.Fatalf("expected prompt draft preserved across cancel, got %q", gotPrompt)
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "将对所选项目文档脱敏密钥后调用 Flash 模型") {
		t.Fatalf("expected explicit single-project scope to default Semantic=ON; got: %v", ct.Texts())
	}

	// 3. Consent reset on scope widening or adding vault project:
	st.addSemanticChoice = loop.SemanticModeOn
	if err := ct.Click("🔒 高管私密金库"); err != nil {
		t.Fatalf("click vault project pill: %v", err)
	}
	settle(ct)
	if st.addSemanticChoice != "" || loop.DefaultSemanticMode([]string{pA.ID, pVault.ID}, e.s.collectAccessibleLoopProjects()) != loop.SemanticModeOff {
		t.Fatalf("expected adding vault project to reset semantic mode back to OFF")
	}
	_ = ct.Click("✓ 🔒 高管私密金库") // untick vault
	st.addSemanticChoice = loop.SemanticModeOn
	_ = ct.Click("全部可访问项目 (2)")
	settle(ct)
	if st.addSemanticChoice != "" {
		t.Fatalf("expected widening to all projects to clear narrow-scope semantic ON choice")
	}
	_ = ct.Click("取消")
	settle(ct)

	// 4. Co-Pilot casual message ("你好") MUST NOT create an unintended Loop!
	st.filterProjectID = ""
	e.s.setStr("loops:cp:in", &st.copilotInput, "你好")
	settle(ct)
	if err := ct.Click("执行"); err != nil {
		t.Fatalf("click Co-Pilot 执行: %v", err)
	}
	settle(ct)
	loopsNow, _ := e.s.LoopsService().Store().ListLoops()
	if len(loopsNow) != 0 {
		t.Fatalf("Co-Pilot greeting '你好' should not create a Loop, got %+v", loopsNow)
	}

	// 5. MCP / Tool create_loop: no project_ids => SemanticModeOff (0 LLM calls); explicit project_ids => SemanticModeOn!
	brokerCalls.Store(0)
	resAll, err := e.s.ManageLoopTool(t.Context(), "create_loop", map[string]any{
		"prompt": "检查合同条款",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	loopAll := resAll.(map[string]any)["loop"].(loop.Loop)
	if loopAll.SemanticMode != loop.SemanticModeOff || brokerCalls.Load() != 0 {
		t.Fatalf("expected create_loop without project_ids to default SemanticModeOff (0 LLM calls), got mode=%q calls=%d",
			loopAll.SemanticMode, brokerCalls.Load())
	}

	// 6. Hard OFF guarantee: SemanticModeOff + "- 语义：..." in RUBRIC.md MUST STILL make 0 LLM calls!
	_, err = e.s.ManageLoopTool(t.Context(), "update_rubric", map[string]any{
		"loop_id":   loopAll.ID,
		"rubric_md": "- 语义：审查所有文档禁用词",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.LoopsService().RunLoop(t.Context(), loopAll.ID, true); err != nil {
		t.Fatal(err)
	}
	if brokerCalls.Load() != 0 {
		t.Fatalf("SemanticMode=off was bypassed by RUBRIC.md '语义：' line! calls=%d", brokerCalls.Load())
	}

	// Explicit non-vault project_ids => defaults SemanticModeOn!
	resScoped, err := e.s.ManageLoopTool(t.Context(), "create_loop", map[string]any{
		"prompt":      "审查营销文案违禁词",
		"project_ids": []any{pA.ID},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	loopScoped := resScoped.(map[string]any)["loop"].(loop.Loop)
	if loopScoped.SemanticMode != loop.SemanticModeOn || brokerCalls.Load() == 0 {
		t.Fatalf("expected scoped create_loop to default SemanticModeOn and invoke Flash LLM, got mode=%q calls=%d",
			loopScoped.SemanticMode, brokerCalls.Load())
	}

	// 7. Verify TearOutSurfaceWithOrigin(..., "reload") does NOT bump z-order / steal focus on an already-open card!
	f1, err := e.s.TearOutSurface("module:" + loopsModuleID + "/" + loopsPageID)
	if err != nil || f1 == nil {
		t.Fatalf("TearOutSurface: %v", err)
	}
	zBefore := f1.z
	e.s.frags.z += 5
	fReload, err := e.s.TearOutSurfaceWithOrigin("module:"+loopsModuleID+"/"+loopsPageID, "reload")
	if err != nil || fReload != f1 || f1.z != zBefore {
		t.Fatalf("expected reload origin not to raise/focus existing floating card (zBefore=%d, zNow=%d)", zBefore, f1.z)
	}
}
