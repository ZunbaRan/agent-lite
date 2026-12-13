package shell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

func TestLegalModuleRegistrationAndSkill(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)

	mod, ok := e.s.moduleRegistry().Lookup(legalModuleID)
	if !ok {
		t.Fatalf("expected built-in module %q registered automatically", legalModuleID)
	}
	if mod.Name != "法律" {
		t.Fatalf("expected module Name '法律', got %q", mod.Name)
	}
	if len(mod.Categories) != 1 || mod.Categories[0].ID != legalCategoryID || mod.Categories[0].Label != "法律案件" {
		t.Fatalf("unexpected categories: %+v", mod.Categories)
	}
	if len(mod.Pages) != 1 || mod.Pages[0].ID != legalHubPageID || mod.Pages[0].Title != "法律案件工作台" {
		t.Fatalf("unexpected pages: %+v", mod.Pages)
	}

	wantActions := map[string]bool{
		"list_cases":         true,
		"get_case":           true,
		"upsert_case":        false,
		"add_deadline":       false,
		"complete_deadline":  false,
		"add_evidence":       false,
		"upcoming_deadlines": true,
	}
	if len(mod.Actions) != len(wantActions) {
		t.Fatalf("expected %d declared actions, got %d: %+v", len(wantActions), len(mod.Actions), mod.Actions)
	}
	for _, act := range mod.Actions {
		wantRO, exists := wantActions[act.Name]
		if !exists {
			t.Fatalf("unexpected declared action %q", act.Name)
		}
		if act.ReadOnly != wantRO {
			t.Fatalf("action %q ReadOnly=%v, want %v", act.Name, act.ReadOnly, wantRO)
		}
	}

	if mod.SkillName != legalModuleID {
		t.Fatalf("expected SkillName %q, got %q", legalModuleID, mod.SkillName)
	}
	for _, kw := range []string{"module_control", "legal-practice", "legal-hub", "cases.json", "upcoming_deadlines"} {
		if !strings.Contains(mod.SkillMarkdown, kw) {
			t.Fatalf("SkillMarkdown missing %q", kw)
		}
	}
}

func TestLegalModuleIsolatedStorageAndActions(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ctx := context.Background()

	// 1. Before any query, cases.json does not exist yet (lazy seed keeps unrelated tests clean).
	casesFile := filepath.Join(e.s.mem.Root(), "modules_data", legalModuleID, "cases.json")
	if _, err := os.Stat(casesFile); !os.IsNotExist(err) {
		t.Fatalf("expected cases.json to be lazily initialized, stat err=%v", err)
	}

	// 2. list_cases lazily seeds 2 realistic cases and writes isolated cases.json.
	res, err := e.s.InvokeModuleAction(ctx, legalModuleID, "list_cases", nil)
	if err != nil || !res.OK {
		t.Fatalf("list_cases failed: res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(casesFile); err != nil {
		t.Fatalf("expected cases.json created under modules_data/legal-practice: %v", err)
	}
	cases, ok := res.Data["cases"].([]LegalCase)
	if !ok || len(cases) != 2 {
		t.Fatalf("expected 2 seeded cases, got %+v", res.Data["cases"])
	}

	// Filter by stage
	resStage, err := e.s.InvokeModuleAction(ctx, legalModuleID, "list_cases", map[string]any{"stage": "开庭"})
	if err != nil || !resStage.OK {
		t.Fatalf("list_cases(stage=开庭) failed: %v", err)
	}
	stageCases := resStage.Data["cases"].([]LegalCase)
	if len(stageCases) != 1 || stageCases[0].Stage != "开庭" {
		t.Fatalf("expected 1 case in 开庭 stage, got %+v", stageCases)
	}

	// 3. get_case by case_no and project_id
	resGet, err := e.s.InvokeModuleAction(ctx, legalModuleID, "get_case", map[string]any{"case_no": "(2026)沪01民初1288号"})
	if err != nil || !resGet.OK {
		t.Fatalf("get_case by case_no failed: %v", err)
	}
	gotCase := resGet.Data["case"].(LegalCase)
	if gotCase.ID != "case-2026-sh-1288" {
		t.Fatalf("unexpected case: %+v", gotCase)
	}

	// 4. upsert_case creates new case + auto-links legal-case project in s.mem
	resUpsert, err := e.s.InvokeModuleAction(ctx, legalModuleID, "upsert_case", map[string]any{
		"title":   "海岳资本股权回购仲裁案",
		"case_no": "(2026)沪仲案字第0918号",
		"client":  "海岳股权投资基金",
		"court":   "上海国际经济贸易仲裁委员会",
		"stage":   "立案",
		"summary": "对赌协议触发回购条款，争议标的 1200 万元。",
	})
	if err != nil || !resUpsert.OK {
		t.Fatalf("upsert_case failed: %v", err)
	}
	newCase := resUpsert.Data["case"].(LegalCase)
	if newCase.ID == "" || newCase.ProjectID == "" {
		t.Fatalf("expected new case with auto-linked project_id, got %+v", newCase)
	}
	foundProj := false
	for _, p := range e.s.mem.ListProjects(false) {
		if p.ID == newCase.ProjectID && p.Kind == legalCategoryID {
			foundProj = true
			break
		}
	}
	if !foundProj {
		t.Fatalf("expected linked legal-case project %q created in memory store", newCase.ProjectID)
	}

	// Update existing case stage via upsert_case
	resUpd, err := e.s.InvokeModuleAction(ctx, legalModuleID, "upsert_case", map[string]any{
		"case_id": newCase.ID,
		"stage":   "调解",
	})
	if err != nil || !resUpd.OK {
		t.Fatalf("upsert_case update failed: %v", err)
	}
	if upd := resUpd.Data["case"].(LegalCase); upd.Stage != "调解" || upd.Title != "海岳资本股权回购仲裁案" {
		t.Fatalf("expected stage updated while preserving title, got %+v", upd)
	}

	// 5. add_deadline, upcoming_deadlines, complete_deadline
	dueDate := e.data.Now().AddDate(0, 0, 1).Format("2006-01-02")
	resDL, err := e.s.InvokeModuleAction(ctx, legalModuleID, "add_deadline", map[string]any{
		"case_id":  newCase.ID,
		"title":    "仲裁庭首轮答辩截止",
		"due_date": dueDate,
		"kind":     "举证",
	})
	if err != nil || !resDL.OK {
		t.Fatalf("add_deadline failed: %v", err)
	}
	addedDL := resDL.Data["deadline"].(LegalDeadline)

	resUp, err := e.s.InvokeModuleAction(ctx, legalModuleID, "upcoming_deadlines", nil)
	if err != nil || !resUp.OK {
		t.Fatalf("upcoming_deadlines failed: %v", err)
	}
	upItems := resUp.Data["deadlines"].([]LegalUpcomingDeadline)
	if len(upItems) < 5 {
		t.Fatalf("expected at least 5 open deadlines, got %d", len(upItems))
	}
	if upItems[0].Deadline.ID != addedDL.ID {
		t.Fatalf("expected earliest deadline %q first, got %+v", addedDL.ID, upItems[0])
	}
	for i := 1; i < len(upItems); i++ {
		if upItems[i].Deadline.DueDate < upItems[i-1].Deadline.DueDate {
			t.Fatalf("upcoming_deadlines not sorted ascending: %s < %s", upItems[i].Deadline.DueDate, upItems[i-1].Deadline.DueDate)
		}
	}

	resDone, err := e.s.InvokeModuleAction(ctx, legalModuleID, "complete_deadline", map[string]any{
		"case_id":     newCase.ID,
		"deadline_id": addedDL.ID,
		"done":        true,
	})
	if err != nil || !resDone.OK {
		t.Fatalf("complete_deadline failed: %v", err)
	}
	resUpAfter, _ := e.s.InvokeModuleAction(ctx, legalModuleID, "upcoming_deadlines", nil)
	for _, it := range resUpAfter.Data["deadlines"].([]LegalUpcomingDeadline) {
		if it.Deadline.ID == addedDL.ID {
			t.Fatalf("completed deadline %q must not appear in upcoming_deadlines", addedDL.ID)
		}
	}

	// 6. add_evidence + reload persistence check from disk
	resEv, err := e.s.InvokeModuleAction(ctx, legalModuleID, "add_evidence", map[string]any{
		"case_id":  newCase.ID,
		"name":     "《增资扩股及回购补充协议》原件",
		"category": "合同",
		"verified": true,
	})
	if err != nil || !resEv.OK {
		t.Fatalf("add_evidence failed: %v", err)
	}

	reloaded := newLegalCaseStore(casesFile, time.Now, false)
	gotReloaded, ok := reloaded.Get(newCase.ID, "", "")
	if !ok {
		t.Fatalf("reloaded store missing case %q", newCase.ID)
	}
	if len(gotReloaded.Evidences) != 1 || !gotReloaded.Evidences[0].Verified || gotReloaded.Evidences[0].Name != "《增资扩股及回购补充协议》原件" {
		t.Fatalf("evidence did not persist across reload: %+v", gotReloaded.Evidences)
	}
}

func TestLegalModuleProjectGroupingAndDetailPanel(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1600)
	settle(ct)

	// Trigger lazy seed so the 2 sample cases & their linked legal-case projects exist.
	_, err := e.s.InvokeModuleAction(context.Background(), legalModuleID, "list_cases", nil)
	if err != nil {
		t.Fatalf("list_cases: %v", err)
	}

	// 1. Projects page groups legal projects under "法律案件"
	e.s.consoleSwitchView(cViewProjects)
	settle(ct)
	projTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"法律案件", "星澜科技诉云帆数据技术开发合同纠纷案", "青禾医疗商业秘密与竞业限制纠纷案"} {
		if !strings.Contains(projTxt, want) {
			t.Fatalf("Projects page missing %q; got: %s", want, projTxt)
		}
	}

	// 2. Project Detail renders custom Legal Case interactive panel
	e.s.console.activeProjectID = "legal-proj-sh1288"
	e.s.console.projectDetailTab = "business"
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	detTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{
		"(2026)沪01民初1288号",
		"星澜科技有限公司（原告）",
		"上海市第一中级人民法院",
		"开庭与法定期限",
		"举证期限届满",
		"证据清单",
		"《技术开发主协议及补充协议》原件",
		"+ 添加期限",
		"+ 添加证据",
	} {
		if !strings.Contains(detTxt, want) {
			t.Fatalf("Project Detail missing %q; got: %s", want, detTxt)
		}
	}

	// 3. Clicking a stage pill ("开庭") updates persisted case stage
	if err := ct.Click("开庭"); err != nil {
		t.Fatalf("click stage 开庭: %v", err)
	}
	settle(ct)
	updated, ok := e.s.legalStore().Get("case-2026-sh-1288", "", "")
	if !ok || updated.Stage != "开庭" {
		t.Fatalf("expected stage updated to 开庭, got %+v", updated)
	}

	// 4. Clicking an unverified evidence item toggles Verified -> true
	if err := ct.Click("首期款 320 万元银行回单"); err != nil {
		t.Fatalf("click evidence toggle: %v", err)
	}
	settle(ct)
	updated, _ = e.s.legalStore().Get("case-2026-sh-1288", "", "")
	verified := false
	for _, ev := range updated.Evidences {
		if ev.ID == "ev-1288-3" {
			verified = ev.Verified
		}
	}
	if !verified {
		t.Fatalf("expected evidence ev-1288-3 toggled to Verified=true")
	}

	// 5. Clicking "+ 添加期限" opens inline deadline form
	if err := ct.Click("+ 添加期限"); err != nil {
		t.Fatalf("click + 添加期限: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "保存期限") {
		t.Fatalf("expected inline deadline form open with 保存期限 button")
	}

	// 6. Fresh legal-case project without pre-existing LegalCase auto-initializes dossier
	freshProj, err := e.s.mem.CreateProjectSpace("legal-proj-fresh", "新立知识产权侵权案", legalCategoryID, "专利侵权诉前评估")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	e.s.console.activeProjectID = freshProj.ID
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	if _, found := e.s.legalStore().Get("", "", freshProj.ID); !found {
		t.Fatalf("expected RenderProjectPanel to auto-initialize LegalCase for fresh legal-case project")
	}
}

func TestLegalModuleDedicatedHubPage(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1600)
	settle(ct)

	// Open the dedicated module page ("legal-hub" / "法律案件工作台")
	e.s.console.activeModuleID = legalModuleID
	e.s.console.activeModulePageID = legalHubPageID
	e.s.consoleSwitchView(cViewModulePage)
	settle(ct)

	hubTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{
		"法律案件工作台",
		"在办案件",
		"待办期限",
		"已核验证据",
		"+ 新建案件",
		"近期开庭与法定期限",
		"星澜科技诉云帆数据技术开发合同纠纷案",
		"青禾医疗商业秘密与竞业限制纠纷案",
		"进入案件 →",
	} {
		if !strings.Contains(hubTxt, want) {
			t.Fatalf("Legal Hub page missing %q; got: %s", want, hubTxt)
		}
	}

	// Open "+ 新建案件" inline form and submit a new case via the form state
	if err := ct.Click("+ 新建案件"); err != nil {
		t.Fatalf("click + 新建案件: %v", err)
	}
	settle(ct)
	st := legalUI(e.s)
	e.s.setStr("legal:new:title", &st.newCaseTitle, "锦程物流运输合同追偿案")
	e.s.setStr("legal:new:caseno", &st.newCaseNo, "(2026)粤03民初3109号")
	e.s.setStr("legal:new:client", &st.newCaseClient, "锦程国际物流有限公司")
	e.s.setStr("legal:new:court", &st.newCaseCourt, "深圳市中级人民法院")
	settle(ct)

	if err := ct.Click("创建案件"); err != nil {
		t.Fatalf("click 创建案件: %v", err)
	}
	settle(ct)
	afterTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(afterTxt, "锦程物流运输合同追偿案") || !strings.Contains(afterTxt, "(2026)粤03民初3109号") {
		t.Fatalf("new case not visible on Legal Hub after creation; got: %s", afterTxt)
	}

	// Clicking "进入案件 →" navigates straight to Project Detail for that case
	if err := ct.Click("进入案件 →"); err != nil {
		t.Fatalf("click 进入案件 →: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewProjectDetail {
		t.Fatalf("expected cViewProjectDetail after clicking 进入案件 →, got %q", e.s.console.view)
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "法律案件档案") {
		t.Fatalf("expected legal case panel rendered inside Project Detail")
	}
}

func TestLegalModuleHarnessControlAndTamperProof(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ctx := context.Background()

	// 1. ModuleController.ListModules exposes legal-practice with 7 actions & bundled skill
	mods := e.s.ListModules()
	found := false
	for _, m := range mods {
		if m.ID == legalModuleID {
			found = true
			if len(m.Actions) != 7 || m.SkillName != legalModuleID {
				t.Fatalf("unexpected ModuleSummary: %+v", m)
			}
		}
	}
	if !found {
		t.Fatalf("expected legal-practice in ListModules(); got %+v", mods)
	}

	// 2. CallModuleAction enforces declared actions and runs upcoming_deadlines
	out, err := e.s.CallModuleAction(ctx, legalModuleID, "upcoming_deadlines", nil)
	if err != nil || !out.OK {
		t.Fatalf("CallModuleAction(upcoming_deadlines) failed: out=%+v err=%v", out, err)
	}
	if _, err := e.s.CallModuleAction(ctx, legalModuleID, "drop_all_cases", nil); err == nil {
		t.Fatalf("expected undeclared action drop_all_cases to be rejected")
	}

	// 3. OpenModulePage & OpenModuleProject navigate cleanly
	if err := e.s.OpenModulePage(legalModuleID, legalHubPageID); err != nil {
		t.Fatalf("OpenModulePage: %v", err)
	}
	if e.s.console.view != cViewModulePage || e.s.console.activeModuleID != legalModuleID || e.s.console.activeModulePageID != legalHubPageID {
		t.Fatalf("unexpected view after OpenModulePage: view=%q mod=%q page=%q", e.s.console.view, e.s.console.activeModuleID, e.s.console.activeModulePageID)
	}
	if err := e.s.OpenModuleProject("legal-proj-sh1288"); err != nil {
		t.Fatalf("OpenModuleProject: %v", err)
	}
	if e.s.console.view != cViewProjectDetail || e.s.console.activeProjectID != "legal-proj-sh1288" {
		t.Fatalf("unexpected view after OpenModuleProject: view=%q proj=%q", e.s.console.view, e.s.console.activeProjectID)
	}

	// 4. ModuleSkillPromptSnippet includes legal-practice guidance
	snippet := e.s.ModuleSkillPromptSnippet()
	if !strings.Contains(snippet, "legal-practice") || !strings.Contains(snippet, "upcoming_deadlines") {
		t.Fatalf("ModuleSkillPromptSnippet missing legal-practice guidance: %s", snippet)
	}

	// 5. Tamper-proof guard blocks direct writes/edits to modules_data/legal-practice/cases.json
	casesFile := filepath.Join(e.s.mem.Root(), "modules_data", legalModuleID, "cases.json")
	if block, reason := e.s.CheckModuleTamperGuard("write", map[string]any{"path": casesFile, "content": "{}"}); !block || reason == "" {
		t.Fatalf("expected tamper guard to block write to cases.json, got block=%v reason=%q", block, reason)
	}
	if block, _ := e.s.CheckModuleTamperGuard("bash", map[string]any{"command": "rm -f " + casesFile}); !block {
		t.Fatalf("expected tamper guard to block bash rm on cases.json")
	}
}
