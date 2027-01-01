package shell

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/loop"
	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

func TestLoopsModuleCrossProjectUIAndTearOutE2E(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	t.Cleanup(func() { e.s.CloseModules() })

	// 1. Seed two accessible projects + one isolated Vault project (L-01)
	p1, err := e.s.mem.CreateProjectSpace("proj-pricing-std", "2027产品定价规范", "general", "定价与SLA标准")
	if err != nil {
		t.Fatalf("CreateProjectSpace p1: %v", err)
	}
	p2, err := e.s.mem.CreateProjectSpace("proj-sales-east", "华东大客户销售组", "general", "客户报价与合同")
	if err != nil {
		t.Fatalf("CreateProjectSpace p2: %v", err)
	}
	pVault, err := e.s.mem.CreateProjectSpace("proj-board-vault", "董事会私密金库", "vault", "私密底价")
	if err != nil {
		t.Fatalf("CreateProjectSpace vault: %v", err)
	}
	viewsExt(e.s).projectScopes[pVault.ID] = "vault"

	p1Dir := filepath.Join(e.s.mem.Root(), "projects", p1.ID)
	p2Dir := filepath.Join(e.s.mem.Root(), "projects", p2.ID)
	pVaultDir := filepath.Join(e.s.mem.Root(), "projects", pVault.ID)
	_ = os.WriteFile(filepath.Join(p1Dir, "official_pricing.md"), []byte("# 官方定价手册\n\n企业版席位费：399 元\n"), 0o600)
	_ = os.WriteFile(filepath.Join(p2Dir, "east_quote.md"), []byte("# 华东报价方案\n\n企业版席位费：299 元\n"), 0o600)
	_ = os.WriteFile(filepath.Join(p2Dir, "service_contract.md"), []byte("# 技术服务合同\n甲方：星河集团\n乙方：华东科技\n本合同约定全年技术支持服务。\n"), 0o600)
	_ = os.WriteFile(filepath.Join(pVaultDir, "vault_secret.md"), []byte("# 私密底价\n\n企业版席位费：77 元\n"), 0o600)

	// 2. Open Loops in L3 Board -> Zero-state catalog counts only non-vault accessible projects (2, not 3!)
	e.s.openModuleBoardPage(loopsModuleID, loopsPageID)
	settle(ct)
	zeroTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{
		"Loops", "开启跨项目业务持续巡检（Loops）", "保持知识库与对外口径一致",
		"预防商机断联与续约客户流失", "加固合同关键条款与履约风控", "Loops 副驾",
	} {
		if !strings.Contains(zeroTxt, want) {
			t.Fatalf("Loops zero-state missing %q; got: %s", want, zeroTxt)
		}
	}

	// 3. Enable KB Loop -> scans p1 & p2 (excluding vault!) and posts Feed digest
	if err := ct.Click("启用 保持知识库与对外口径一致"); err != nil {
		t.Fatalf("click enable KB loop: %v", err)
	}
	settle(ct)
	ovTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"保持知识库与对外口径一致", "1 组", "企业版席位费", "查看方案 →"} {
		if !strings.Contains(ovTxt, want) {
			t.Fatalf("Loops overview after baseline run missing %q; got: %s", want, ovTxt)
		}
	}
	if strings.Contains(ovTxt, "77 元") {
		t.Fatalf("isolated vault figure leaked into default all-projects Loop: %s", ovTxt)
	}
	if e.s.data != nil && e.s.data.Feeds != nil {
		posts := e.s.data.Feeds.ListPosts("", false)
		if len(posts) == 0 || !strings.Contains(posts[0].Title, "保持知识库与对外口径一致") {
			t.Fatalf("expected Loop run to publish a FeedPost digest, got %+v", posts)
		}
		if strings.Contains(posts[0].Body, "77 元") {
			t.Fatalf("isolated vault content leaked into FeedPost: %+v", posts[0])
		}
	}

	// 4. Drill into the cross-project Insight -> see Citations, Option A vs Option B, and Co-Pilot context chip
	if err := ct.Click("查看方案 →"); err != nil {
		t.Fatalf("click 查看方案 →: %v", err)
	}
	settle(ct)
	insTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"★ 推荐方案 A", "备选方案 B", "复制行动包", "生成待审变更", "📌 当前建议："} {
		if !strings.Contains(insTxt, want) {
			t.Fatalf("Insight decision view missing %q; got: %s", want, insTxt)
		}
	}

	// 5. Tear out BOTH the compact 400x640 Loops module surface AND the single-insight decision card,
	//    verifying isolated navigation (clicking ← 返回 on compact card does NOT disturb main Board!)
	//    and Edit Solution modal inside the torn-out single-insight card!
	_, activeInsID := e.s.loopsState().getActiveIDs()
	wDef, hDef := surfaceDefaultSize("module:" + loopsModuleID + "/" + loopsPageID)
	if wDef != 400 || hDef != 640 {
		t.Fatalf("expected default Loops module tear-out size 400x640 (L-50), got %dx%d", wDef, hDef)
	}

	singleFrag, err := e.s.TearOutSurface("loop-insight:" + activeInsID)
	if err != nil {
		t.Fatalf("TearOutSurface(loop-insight): %v", err)
	}
	singleTester := ui.NewTester(singleFrag.view, 440, 620)
	settle(singleTester)
	if !strings.Contains(strings.Join(singleTester.Texts(), " | "), "★ 推荐方案 A") {
		t.Fatalf("torn-out loop-insight card missing Option A; got: %s", strings.Join(singleTester.Texts(), " | "))
	}
	if err := singleTester.Click("编辑方案"); err != nil {
		t.Fatalf("click 编辑方案 in torn-out card: %v", err)
	}
	settle(singleTester)
	if !strings.Contains(strings.Join(singleTester.Texts(), " | "), "编辑方案规格与修订草稿") {
		t.Fatalf("expected Edit Solution modal to render inside torn-out insight card (L-28); got: %s", strings.Join(singleTester.Texts(), " | "))
	}
	_ = singleTester.Click("取消")
	settle(singleTester)

	modFrag, err := e.s.TearOutSurface("module:" + loopsModuleID + "/" + loopsPageID)
	if err != nil {
		t.Fatalf("TearOutSurface(module:loops): %v", err)
	}
	modCompact := ui.NewTester(modFrag.view, 400, 640)
	settle(modCompact)
	if err := modCompact.Click("← 返回"); err != nil {
		t.Fatalf("400x640 compact Loops phone shell missing ← 返回: %v", err)
	}
	settle(modCompact)
	settle(ct)
	_, boardStillIns := e.s.loopsState().getActiveIDs()
	if boardStillIns != activeInsID {
		t.Fatalf("clicking ← 返回 on compact floating card hijacked main Board activeInsightID (got %q, want %q)", boardStillIns, activeInsID)
	}

	// 6. Ask Co-Pilot a question ("为什么？") -> answers from evidence WITHOUT polluting DraftContent (L-24);
	//    then give an explicit revision ("方案 A 补充老客户三个月价格保护期") -> bumps Option A to v2!
	st := e.s.loopsState()
	e.s.setStr("loops:cp:in", &st.copilotInput, "为什么会出现这个冲突？")
	settle(ct)
	if err := ct.Click("执行"); err != nil {
		t.Fatalf("click Co-Pilot 执行 question: %v", err)
	}
	settle(ct)
	insAfterQ, _ := e.s.LoopsService().Store().GetInsight(activeInsID)
	if strings.Contains(insAfterQ.Solutions[0].DraftContent, "为什么会出现这个冲突") {
		t.Fatalf("Co-Pilot question polluted DraftContent (L-24): %s", insAfterQ.Solutions[0].DraftContent)
	}

	e.s.setStr("loops:cp:in", &st.copilotInput, "方案 A 补充老客户三个月价格保护期")
	settle(ct)
	if err := ct.Click("执行"); err != nil {
		t.Fatalf("click Co-Pilot 执行 revision: %v", err)
	}
	settle(ct)
	revTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(revTxt, "v2") || !strings.Contains(revTxt, "确认采纳修订") {
		t.Fatalf("expected Co-Pilot revision v2 and 确认采纳修订 button; got: %s", revTxt)
	}

	// 7. Copy Action Pack -> includes user's latest Co-Pilot revision (L-22);
	//    Apply ChangeSet -> replaces 299 元 with 399 元 (L-07), preserves revision, AND marks InsightResolved (L-08)!
	insObj, err := e.s.LoopsService().Store().GetInsight(activeInsID)
	if err != nil || len(insObj.Solutions) == 0 {
		t.Fatalf("GetInsight: %v", err)
	}
	if err := e.s.CopySolutionActionPack(insObj.Solutions[0].ID); err != nil {
		t.Fatalf("CopySolutionActionPack: %v", err)
	}
	if !strings.Contains(e.s.testClipboard, "老客户三个月价格保护期") {
		t.Fatalf("expected CopySolutionActionPack to include latest user edit (L-22), got %q", e.s.testClipboard)
	}
	cs, err := e.s.LoopsService().StartSolution(insObj.Solutions[0].ID)
	if err != nil {
		t.Fatalf("StartSolution: %v", err)
	}
	if err := e.s.ApplyOrProposeChangeSet(cs.ID); err != nil {
		t.Fatalf("ApplyOrProposeChangeSet: %v", err)
	}
	updatedBytes, _ := os.ReadFile(filepath.Join(p2Dir, "east_quote.md"))
	if !strings.Contains(string(updatedBytes), "399 元") || strings.Contains(string(updatedBytes), "299 元") {
		t.Fatalf("expected Option A apply to replace 299 元 with 399 元 on disk (L-07); got: %s", string(updatedBytes))
	}
	if !strings.Contains(string(updatedBytes), "老客户三个月价格保护期") {
		t.Fatalf("expected merged file on disk to include Co-Pilot revision; got: %s", string(updatedBytes))
	}
	resolvedIns, _ := e.s.LoopsService().Store().GetInsight(activeInsID)
	if resolvedIns.Status != loop.InsightResolved {
		t.Fatalf("expected applied ChangeSet to mark insight InsightResolved (L-08), got %q", resolvedIns.Status)
	}
	settle(singleTester)
	if !strings.Contains(strings.Join(singleTester.Texts(), " | "), "✓ 已解决") {
		t.Fatalf("expected torn-out insight card to display ✓ 已解决 status banner (L-29); got: %s", strings.Join(singleTester.Texts(), " | "))
	}

	// 8. Verify MCP `loop_manage` read-only purity + `[]any` project_ids + off-thread race safety (P0-2 & L-03 & L-31)
	mcpSrv := mcpserver.New(e.s.data, e.s.reg, e.s.UI())
	mcpSrv.SetLoopController(e.s)
	if _, err := e.s.ManageLoopTool(t.Context(), "create_loop", map[string]any{"prompt": "检查合同责任上限"}, true); err == nil {
		t.Fatalf("expected readOnlyGuard=true to block mutating create_loop")
	}
	createdRes, err := e.s.ManageLoopTool(t.Context(), "create_loop", map[string]any{
		"prompt":      "检查合同责任上限",
		"project_ids": []any{p2.ID},
	}, false)
	if err != nil || createdRes == nil {
		t.Fatalf("expected interactive ManageLoopTool(create_loop with []any project_ids) to succeed: %v", err)
	}
	createdMap := createdRes.(map[string]any)
	createdLegalLoop := createdMap["loop"].(loop.Loop)
	if len(createdLegalLoop.ProjectIDs) != 1 || createdLegalLoop.ProjectIDs[0] != p2.ID {
		t.Fatalf("expected []any project_ids to be preserved (L-31), got %+v", createdLegalLoop.ProjectIDs)
	}

	// Concurrent off-thread ManageLoopTool calls while UI renders frames (verifies 0 data race under -race!)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = e.s.ManageLoopTool(t.Context(), "update_rubric", map[string]any{
				"loop_id":   createdLegalLoop.ID,
				"rubric_md": "优先标注单边无限责任条款",
			}, false)
			_, _ = e.s.ManageLoopTool(t.Context(), "run_loop", map[string]any{"loop_id": createdLegalLoop.ID}, false)
		}()
	}
	for i := 0; i < 6; i++ {
		ct.Frame()
	}
	wg.Wait()
	settle(ct)

	// 9. Open Project p2 -> Loops tab renders AND clicking "+ 新建项目 Loop" navigates to Loops with modal open (L-26)!
	e.s.console.activeProjectID = p2.ID
	e.s.console.projectDetailTab = "loops"
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	projLoopsTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(projLoopsTxt, "覆盖本项目的巡检 Loops") {
		t.Fatalf("expected in-frame Project Loops tab to render; got: %s", projLoopsTxt)
	}
	if err := ct.Click("+ 新建项目 Loop"); err != nil {
		t.Fatalf("click + 新建项目 Loop in project tab: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "新建业务巡检 Loop") {
		t.Fatalf("expected + 新建项目 Loop in project tab to open Add Loop modal on Loops board (L-26); got: %s", strings.Join(ct.Texts(), " | "))
	}
}

func TestLoopsApplyPathTraversalSymlinkAndMountedFolderSafety(t *testing.T) {
	e, _ := newConsoleViewsTestEnv(t)
	t.Cleanup(func() { e.s.CloseModules() })

	p, err := e.s.mem.CreateProjectSpace("proj-sec", "安全边界项目", "general", "路径与挂载测试")
	if err != nil {
		t.Fatal(err)
	}
	pDir := filepath.Join(e.s.mem.Root(), "projects", p.ID)
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside_target.md")
	_ = os.WriteFile(outsideFile, []byte("DO_NOT_TOUCH"), 0o600)
	_ = os.Symlink(outsideFile, filepath.Join(pDir, "sym_escape.md"))

	mountDir := t.TempDir()
	mountedDoc := filepath.Join(mountDir, "mounted_quote.md")
	_ = os.WriteFile(mountedDoc, []byte("# 挂载报价\n席位费：299 元\n"), 0o600)
	if _, err := e.s.mem.BindExternalFolder(p.ID, mountDir, "外部报价夹"); err != nil {
		t.Fatalf("BindExternalFolder: %v", err)
	}

	svc := e.s.LoopsService()
	l, err := svc.Store().CreateLoop(loop.Loop{Title: "安全核验", Objective: "测试写边界"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Seed a dummy insight & solution to attach malicious and mounted ChangeSets
	_, _ = svc.RunLoop(t.Context(), l.ID, true)
	// Create an insight row directly via a conflict so foreign keys are satisfied
	_ = os.WriteFile(filepath.Join(pDir, "std.md"), []byte("企业版席位费：399 元\n"), 0o600)
	_ = os.WriteFile(mountedDoc, []byte("企业版席位费：299 元\n"), 0o600)
	_, _ = svc.RunLoop(t.Context(), l.ID, true)
	insList, _ := svc.Store().ListInsights(l.ID, loop.InsightActive)
	if len(insList) == 0 || len(insList[0].Solutions) == 0 {
		t.Fatalf("expected conflict insight across project and mounted folder")
	}
	sol := insList[0].Solutions[0]

	// 1. Valid mounted_1/mounted_quote.md ChangeSet MUST merge and write cleanly (P1-2)!
	csMounted, err := svc.StartSolution(sol.ID)
	if err != nil {
		t.Fatalf("StartSolution mounted: %v", err)
	}
	if err := e.s.ApplyOrProposeChangeSet(csMounted.ID); err != nil {
		t.Fatalf("expected valid mounted_1/ ChangeSet apply to succeed (P1-2), got: %v", err)
	}
	gotMounted, _ := os.ReadFile(mountedDoc)
	if !strings.Contains(string(gotMounted), "399 元") {
		t.Fatalf("expected mounted file updated to 399 元, got: %s", string(gotMounted))
	}

	// 2. Malicious TargetPath attacks (`../../pwned.md`, `sym_escape.md`, `_meta/pwned.json`, `mounted_1/../../pwned.md`) MUST ALL fail closed (P0-1)!
	attacks := []string{
		"../../outside_pwned.md",
		"sym_escape.md",
		"_meta/pwned_meta.json",
		"mounted_1/../../outside_mount_pwned.md",
	}
	for _, evilPath := range attacks {
		evilCS, serr := svc.Store().SaveChangeSet(loop.ChangeSet{
			LoopID:     l.ID,
			InsightID:  insList[0].ID,
			SolutionID: sol.ID,
			Status:     loop.ChangeSetInReview,
			Items: []loop.ChangeItem{{
				Kind:            loop.DeliverProposalDiff,
				Title:           "probe " + evilPath,
				ProjectID:       p.ID,
				TargetPath:      evilPath,
				ProposedContent: "PWNED",
			}},
		})
		if serr != nil {
			t.Fatal(serr)
		}
		if err := e.s.ApplyOrProposeChangeSet(evilCS.ID); err == nil {
			t.Fatalf("expected ApplyOrProposeChangeSet to reject malicious path %q (P0-1), but it succeeded!", evilPath)
		}
	}
	stillUntouched, _ := os.ReadFile(outsideFile)
	if string(stillUntouched) != "DO_NOT_TOUCH" {
		t.Fatalf("symlink target outside project was modified: %q", string(stillUntouched))
	}
}
