package shell

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

func TestLoopsModuleCrossProjectUIAndTearOutE2E(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	// 1. Seed two accessible projects with a cross-project pricing contradiction + contract missing liability cap
	p1, err := e.s.mem.CreateProjectSpace("proj-pricing-std", "2027产品定价规范", "general", "定价与SLA标准")
	if err != nil {
		t.Fatalf("CreateProjectSpace p1: %v", err)
	}
	p2, err := e.s.mem.CreateProjectSpace("proj-sales-east", "华东大客户销售组", "general", "客户报价与合同")
	if err != nil {
		t.Fatalf("CreateProjectSpace p2: %v", err)
	}
	p1Dir := filepath.Join(e.s.mem.Root(), "projects", p1.ID)
	p2Dir := filepath.Join(e.s.mem.Root(), "projects", p2.ID)
	_ = os.WriteFile(filepath.Join(p1Dir, "official_pricing.md"), []byte("# 官方定价手册\n\n企业版席位费：399 元\n"), 0o600)
	_ = os.WriteFile(filepath.Join(p2Dir, "east_quote.md"), []byte("# 华东报价方案\n\n企业版席位费：299 元\n"), 0o600)
	_ = os.WriteFile(filepath.Join(p2Dir, "service_contract.md"), []byte("# 技术服务合同\n甲方：星河集团\n本合同约定全年技术支持服务。\n"), 0o600)

	// 2. Open Loops in L3 Board -> Zero-state catalog shows pan-business packs across both accessible projects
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

	// 3. Enable the first pack ("保持知识库与对外口径一致") -> runs baseline scan across both projects & posts Feed digest!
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
	if e.s.data != nil && e.s.data.Feeds != nil {
		posts := e.s.data.Feeds.ListPosts("", false)
		if len(posts) == 0 || !strings.Contains(posts[0].Title, "保持知识库与对外口径一致") {
			t.Fatalf("expected Loop run to publish a FeedPost digest, got %+v", posts)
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

	// 5. Tear out BOTH the compact 400x640 Loops module surface AND the single-insight 400x640 decision card!
	activeInsID := e.s.loopsState().activeInsightID
	singleFrag, err := e.s.TearOutSurface("loop-insight:" + activeInsID)
	if err != nil {
		t.Fatalf("TearOutSurface(loop-insight): %v", err)
	}
	singleTester := ui.NewTester(singleFrag.view, 400, 640)
	settle(singleTester)
	if !strings.Contains(strings.Join(singleTester.Texts(), " | "), "★ 推荐方案 A") {
		t.Fatalf("torn-out 400x640 loop-insight card missing Option A; got: %s", strings.Join(singleTester.Texts(), " | "))
	}

	modFrag, err := e.s.TearOutSurface("module:" + loopsModuleID + "/" + loopsPageID)
	if err != nil {
		t.Fatalf("TearOutSurface(module:loops): %v", err)
	}
	modCompact := ui.NewTester(modFrag.view, 400, 640)
	settle(modCompact)
	if !strings.Contains(strings.Join(modCompact.Texts(), " | "), "← 返回") {
		t.Fatalf("400x640 compact Loops phone shell missing ← 返回 header; got: %s", strings.Join(modCompact.Texts(), " | "))
	}

	// 6. Use Loops Co-Pilot to revise Option A -> bumps Option A to v2 & opens staged ChangeSet diff!
	st := e.s.loopsState()
	e.s.setStr("loops:cp:in", &st.copilotInput, "方案 A 补充老客户三个月价格保护期")
	settle(ct)
	if err := ct.Click("执行"); err != nil {
		t.Fatalf("click Co-Pilot 执行: %v", err)
	}
	settle(ct)
	revTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(revTxt, "v2") || !strings.Contains(revTxt, "确认采纳修订") {
		t.Fatalf("expected Co-Pilot revision v2 and 确认采纳修订 button; got: %s", revTxt)
	}

	// 7. Copy Action Pack -> copies full Markdown brief to clipboard; Apply ChangeSet -> writes merged revision to disk!
	insObj, err := e.s.LoopsService().Store().GetInsight(activeInsID)
	if err != nil || len(insObj.Solutions) == 0 {
		t.Fatalf("GetInsight: %v", err)
	}
	if err := e.s.CopySolutionActionPack(insObj.Solutions[0].ID); err != nil {
		t.Fatalf("CopySolutionActionPack: %v", err)
	}
	if !strings.Contains(e.s.testClipboard, "# 行动执行包") {
		t.Fatalf("expected action brief copied to clipboard, got %q", e.s.testClipboard)
	}
	cs, err := e.s.LoopsService().StartSolution(insObj.Solutions[0].ID)
	if err != nil {
		t.Fatalf("StartSolution: %v", err)
	}
	if err := e.s.ApplyOrProposeChangeSet(cs.ID); err != nil {
		t.Fatalf("ApplyOrProposeChangeSet: %v", err)
	}
	updatedBytes, _ := os.ReadFile(filepath.Join(p2Dir, "east_quote.md"))
	if !strings.Contains(string(updatedBytes), "老客户三个月价格保护期") {
		t.Fatalf("expected merged file on disk to include Co-Pilot revision; got: %s", string(updatedBytes))
	}

	// 8. Verify MCP `loop_manage` read-only guard vs interactive creation
	mcpSrv := mcpserver.New(e.s.data, e.s.reg, e.s.UI())
	mcpSrv.SetLoopController(e.s)
	if _, err := e.s.ManageLoopTool(t.Context(), "create_loop", map[string]any{"prompt": "检查合同责任上限"}, true); err == nil {
		t.Fatalf("expected readOnlyGuard=true to block mutating create_loop")
	}
	createdRes, err := e.s.ManageLoopTool(t.Context(), "create_loop", map[string]any{"prompt": "检查合同责任上限"}, false)
	if err != nil || createdRes == nil {
		t.Fatalf("expected interactive ManageLoopTool(create_loop) to succeed: %v", err)
	}

	// 9. Open Project p2 -> Loops tab automatically surfaces because active Insights cover p2!
	e.s.console.activeProjectID = p2.ID
	e.s.console.projectDetailTab = "loops"
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	projLoopsTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(projLoopsTxt, "覆盖本项目的巡检 Loops") {
		t.Fatalf("expected in-frame Project Loops tab to render; got: %s", projLoopsTxt)
	}
}
