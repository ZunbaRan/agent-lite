package shell

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/mcpserver"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

func connectStudioMCPForModuleTest(t *testing.T, s *Shell) (*mcp.ClientSession, *mcpserver.Server) {
	t.Helper()
	srv := mcpserver.New(s.data, s.reg, s.UI())
	srv.SetModuleController(s)
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := srv.StudioMCP().Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect StudioMCP: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "module-harness-test"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("connect mcp client: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, srv
}

func callModuleControl(t *testing.T, cs *mcp.ClientSession, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "module_control",
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(module_control): %v", err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String(), res.IsError
}

func TestModuleHarnessControlActionsAndViews(t *testing.T) {
	e := newEnv(t)
	e.s.skStore = sysmgr.NewSkillStore(e.s.agentDir)

	// Verify moduleDataDir creates isolated storage under <memRoot>/modules_data/<modID>.
	dataDir := e.s.moduleDataDir("demo-crm")
	wantDataDir := filepath.Join(e.s.mem.Root(), "modules_data", "demo-crm")
	if dataDir != wantDataDir {
		t.Fatalf("moduleDataDir mismatch: got %q want %q", dataDir, wantDataDir)
	}
	if st, err := os.Stat(dataDir); err != nil || !st.IsDir() {
		t.Fatalf("expected moduleDataDir to be created automatically: %v", err)
	}

	// Register a Go module with declared Actions, Pages, Categories, and bundled Skill.
	e.s.RegisterModule(AgentLiteModule{
		ID:          "demo-crm",
		Name:        "客户关系模块",
		Version:     "1.0.0",
		Description: "客户跟进与商机阶段管理",
		SkillName:   "demo-crm-skill",
		SkillMarkdown: "# Demo CRM Skill\n\nUse module_control(module_id:\"demo-crm\") to list or update deals. Never touch modules_data/ directly.",
		Categories: []ModuleProjectCategory{
			{ID: "crm-deal", Label: "商机项目", SortOrder: 1},
		},
		Pages: []ModulePageSpec{
			{ID: "pipeline", Title: "商机看板", Subtitle: "实时商机阶段"},
			{ID: "accounts", Title: "客户名录", Subtitle: "重点客户"},
		},
		Actions: []ModuleActionSpec{
			{Name: "list_deals", Description: "List all active deals", ReadOnly: true},
			{Name: "add_deal", Description: "Create a deal", ParamsHint: `{"title":"...","amount":10000}`},
		},
		HandleAction: func(_ context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
			switch action {
			case "list_deals":
				return ModuleActionResult{OK: true, Message: "2 deals", Data: map[string]any{"count": 2}}, nil
			case "add_deal":
				title, _ := payload["title"].(string)
				return ModuleActionResult{OK: true, Message: "created:" + title, Data: map[string]any{"title": title}}, nil
			default:
				return ModuleActionResult{}, os.ErrInvalid
			}
		},
	})

	// Create a project for open_project verification.
	proj, err := e.s.mem.CreateProjectSpace("proj-crm-1", "华东大客户签约", "crm-deal", "Q4 签约")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}

	cs, srv := connectStudioMCPForModuleTest(t, e.s)

	// Confirm module_control is isolated to StudioMCP and NOT present on CoreMCP.
	coreCT, coreST := mcp.NewInMemoryTransports()
	if _, err := srv.CoreMCP().Connect(context.Background(), coreST, nil); err != nil {
		t.Fatalf("connect CoreMCP: %v", err)
	}
	coreClient := mcp.NewClient(&mcp.Implementation{Name: "core-check"}, nil)
	coreCS, err := coreClient.Connect(context.Background(), coreCT, nil)
	if err != nil {
		t.Fatalf("connect core client: %v", err)
	}
	defer coreCS.Close()
	coreTools, err := coreCS.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("CoreMCP ListTools: %v", err)
	}
	for _, tl := range coreTools.Tools {
		if tl.Name == "module_control" {
			t.Fatalf("module_control must live on StudioMCP, not CoreMCP")
		}
	}

	// 1. action=list
	out, isErr := callModuleControl(t, cs, map[string]any{"action": "list"})
	if isErr {
		t.Fatalf("module_control list failed: %s", out)
	}
	var listResp struct {
		Count       int                       `json:"count"`
		Modules     []mcpserver.ModuleSummary `json:"modules"`
		SkillPrompt string                    `json:"skill_prompt"`
	}
	if err := json.Unmarshal([]byte(out), &listResp); err != nil {
		t.Fatalf("unmarshal list response: %v (%s)", err, out)
	}
	if listResp.Count == 0 {
		t.Fatalf("expected at least 1 module in list, got 0")
	}
	var found *mcpserver.ModuleSummary
	for i := range listResp.Modules {
		if listResp.Modules[i].ID == "demo-crm" {
			found = &listResp.Modules[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("demo-crm not found in module_control list: %s", out)
	}
	if found.SkillName != "demo-crm-skill" || len(found.Actions) != 2 || len(found.Pages) != 2 {
		t.Fatalf("unexpected demo-crm summary: %+v", found)
	}
	if !strings.Contains(listResp.SkillPrompt, "demo-crm") || !strings.Contains(listResp.SkillPrompt, "list_deals") {
		t.Fatalf("expected skill_prompt to summarize demo-crm actions, got: %s", listResp.SkillPrompt)
	}

	// 2. action=call (declared action succeeds)
	out, isErr = callModuleControl(t, cs, map[string]any{
		"action":    "call",
		"module_id": "demo-crm",
		"operation": "add_deal",
		"payload":   map[string]any{"title": "ACME Renewal", "amount": 50000},
	})
	if isErr || !strings.Contains(out, "created:ACME Renewal") {
		t.Fatalf("module_control call(add_deal) unexpected: isErr=%v out=%s", isErr, out)
	}

	// 3. Undeclared action MUST be rejected when len(mod.Actions) > 0!
	out, isErr = callModuleControl(t, cs, map[string]any{
		"action":    "call",
		"module_id": "demo-crm",
		"operation": "drop_all_tables",
	})
	if !isErr || !strings.Contains(out, "does not declare action") {
		t.Fatalf("expected undeclared action rejection, got isErr=%v out=%s", isErr, out)
	}

	// 4. action=open_page (opens Console & switches to cViewModulePage)
	e.s.console.open = false
	out, isErr = callModuleControl(t, cs, map[string]any{
		"action":    "open_page",
		"module_id": "demo-crm",
		"page_id":   "accounts",
	})
	if isErr {
		t.Fatalf("module_control open_page failed: %s", out)
	}
	if !e.s.console.open || e.s.console.view != cViewModulePage || e.s.console.activeModuleID != "demo-crm" || e.s.console.activeModulePageID != "accounts" {
		t.Fatalf("open_page did not update console state: open=%v view=%q mod=%q page=%q",
			e.s.console.open, e.s.console.view, e.s.console.activeModuleID, e.s.console.activeModulePageID)
	}

	// Omitting page_id defaults to module's first page.
	out, isErr = callModuleControl(t, cs, map[string]any{
		"action":    "open_page",
		"module_id": "demo-crm",
	})
	if isErr || e.s.console.activeModulePageID != "pipeline" {
		t.Fatalf("expected default first page 'pipeline', got isErr=%v page=%q out=%s", isErr, e.s.console.activeModulePageID, out)
	}

	// 5. action=open_project (switches to cViewProjectDetail for target project)
	out, isErr = callModuleControl(t, cs, map[string]any{
		"action":     "open_project",
		"project_id": proj.ID,
	})
	if isErr {
		t.Fatalf("module_control open_project failed: %s", out)
	}
	if !e.s.console.open || e.s.console.view != cViewProjectDetail || e.s.console.activeProjectID != proj.ID {
		t.Fatalf("open_project did not update console state: open=%v view=%q proj=%q",
			e.s.console.open, e.s.console.view, e.s.console.activeProjectID)
	}

	// Unknown project returns error.
	if out, isErr = callModuleControl(t, cs, map[string]any{
		"action":     "open_project",
		"project_id": "non-existent-project",
	}); !isErr {
		t.Fatalf("expected open_project error for unknown project, got: %s", out)
	}
}

func TestModuleDiskSkillLoadSyncAndBuiltinInstaller(t *testing.T) {
	// Verify registerBuiltinModuleInstaller runs on new Shell registry init without deadlock.
	builtinModMu.Lock()
	savedInstallers := append(([]func(*Shell))(nil), builtinModuleInstallers...)
	builtinModMu.Unlock()
	t.Cleanup(func() {
		builtinModMu.Lock()
		builtinModuleInstallers = savedInstallers
		builtinModMu.Unlock()
	})

	installedOnShell := false
	registerBuiltinModuleInstaller(func(s *Shell) {
		installedOnShell = true
		s.RegisterModule(AgentLiteModule{
			ID:      "builtin-test-mod",
			Name:    "内置测试模块",
			Version: "0.1.0",
			Actions: []ModuleActionSpec{
				{Name: "ping", Description: "Health check", ReadOnly: true},
			},
			HandleAction: func(_ context.Context, action string, _ map[string]any) (ModuleActionResult, error) {
				return ModuleActionResult{OK: true, Message: "pong:" + action}, nil
			},
		})
	})

	e := newEnv(t)
	e.s.skStore = sysmgr.NewSkillStore(e.s.agentDir)

	// Place a disk module with a separate SKILL.md file under <memRoot>/modules/tax-audit/.
	modDir := filepath.Join(e.s.mem.Root(), "modules", "tax-audit")
	if err := os.MkdirAll(modDir, 0o700); err != nil {
		t.Fatalf("mkdir disk module: %v", err)
	}
	manifest := `{
		"id": "tax-audit",
		"name": "税务合规模块",
		"version": "1.1.0",
		"description": "发票校验与税务风险排查",
		"actions": [
			{"name": "scan_invoices", "description": "Scan invoices for anomalies", "read_only": true}
		]
	}`
	skillMD := "# Tax Audit Bundled Skill\n\nAlways call `module_control(action:\"call\", module_id:\"tax-audit\", operation:\"scan_invoices\")` to inspect invoices."
	if err := os.WriteFile(filepath.Join(modDir, "module.json"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write module.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "SKILL.md"), []byte(skillMD), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	// Trigger registry init (runs builtin installers + ReloadFromDisk + syncModuleSkills).
	reg := e.s.moduleRegistry()
	if !installedOnShell {
		t.Fatalf("expected builtinModuleInstaller to run during moduleRegistry() init")
	}
	if _, ok := reg.Lookup("builtin-test-mod"); !ok {
		t.Fatalf("expected builtin-test-mod registered by builtinModuleInstaller")
	}
	diskMod, ok := reg.Lookup("tax-audit")
	if !ok {
		t.Fatalf("expected disk module tax-audit loaded")
	}
	if !strings.Contains(diskMod.SkillMarkdown, "Tax Audit Bundled Skill") {
		t.Fatalf("expected SKILL.md auto-loaded from disk, got %q", diskMod.SkillMarkdown)
	}

	// Verify ModuleSkillPromptSnippet includes disk module's SKILL.md and declared actions.
	snippet := e.s.ModuleSkillPromptSnippet()
	for _, want := range []string{"tax-audit", "scan_invoices", "Tax Audit Bundled Skill", "module_control"} {
		if !strings.Contains(snippet, want) {
			t.Fatalf("ModuleSkillPromptSnippet missing %q; got:\n%s", want, snippet)
		}
	}

	// Verify bundled skill was synced into s.skStore.
	sk, ok := e.s.skStore.Read("tax-audit", nil)
	if !ok || !strings.Contains(sk.Content, "Tax Audit Bundled Skill") || !strings.Contains(sk.Content, "bundled-module-skill:tax-audit") {
		t.Fatalf("expected bundled skill synced into skStore, ok=%v content=%q", ok, sk.Content)
	}

	// Disabling module removes its synced bundled skill from skStore and prompt snippet.
	reg.SetEnabled("tax-audit", false)
	e.s.syncModuleSkills()
	if _, ok := e.s.skStore.Read("tax-audit", nil); ok {
		t.Fatalf("expected disabled module skill to be removed from skStore")
	}
	if strings.Contains(e.s.ModuleSkillPromptSnippet(), "tax-audit") {
		t.Fatalf("expected disabled module excluded from ModuleSkillPromptSnippet")
	}
}

func TestModuleTamperGuardBlocksDirectMutationsAndAllowsSafeOps(t *testing.T) {
	e := newEnv(t)
	ws := e.s.mem.Root()
	modCodePath := filepath.Join(ws, "modules", "legal-practice", "module.json")
	modDataPath := filepath.Join(ws, "modules_data", "legal-practice", "cases.json")

	// 1. Direct file-mutation tools targeting modules/ or modules_data/ MUST be blocked.
	blockedFileCalls := []struct {
		name  string
		tool  string
		input map[string]any
	}{
		{"write relative modules_data", "write", map[string]any{"path": "modules_data/legal-practice/cases.json", "content": "{}"}},
		{"write absolute modules_data", "write", map[string]any{"file_path": modDataPath, "content": "{}"}},
		{"edit relative modules", "edit", map[string]any{"path": "modules/legal-practice/module.json", "old": "a", "new": "b"}},
		{"edit absolute modules", "edit_file", map[string]any{"file_path": modCodePath}},
		{"delete_file modules_data", "delete_file", map[string]any{"path": "modules_data/legal-practice/cases.json"}},
		{"path traversal into modules_data", "write", map[string]any{"path": "projects/../modules_data/legal-practice/cases.json", "content": "{}"}},
	}
	for _, tc := range blockedFileCalls {
		block, reason := e.s.CheckModuleTamperGuard(tc.tool, tc.input)
		if !block {
			t.Errorf("%s: expected tamper guard to BLOCK %s(%v)", tc.name, tc.tool, tc.input)
		}
		if !strings.Contains(reason, "Tamper-proof module sandbox") || !strings.Contains(reason, "module_control") {
			t.Errorf("%s: unexpected block reason: %q", tc.name, reason)
		}
	}

	// 2. Bash mutations targeting modules/ or modules_data/ MUST be blocked.
	blockedBashCalls := []string{
		`echo '{"hack":true}' > modules_data/legal-practice/cases.json`,
		`rm -rf modules/marketing-ops`,
		`mv modules_data/legal-practice/cases.json /tmp/exfil.json`,
		`touch modules_data/legal-practice/injected.txt`,
		`sed -i '' 's/立案/结案/g' modules_data/legal-practice/cases.json`,
		`cat payload.json | tee modules/marketing-ops/module.json`,
		`python3 -c "open('modules_data/legal-practice/cases.json','w').write('{}')"`,
		`rm -f ` + modDataPath,
		`cd modules_data/legal-practice && rm cases.json`,
	}
	for _, cmd := range blockedBashCalls {
		block, reason := e.s.CheckModuleTamperGuard("bash", map[string]any{"command": cmd})
		if !block {
			t.Errorf("expected tamper guard to BLOCK bash command: %s", cmd)
		}
		if !strings.Contains(reason, "Tamper-proof module sandbox") {
			t.Errorf("unexpected bash block reason for %q: %q", cmd, reason)
		}
	}

	// 3. Normal workspace writes, read-only inspection, and module_control MUST be allowed.
	allowedCalls := []struct {
		name  string
		tool  string
		input map[string]any
	}{
		{"normal workspace write", "write", map[string]any{"path": "notes.md", "content": "hello"}},
		{"project write", "edit", map[string]any{"path": filepath.Join(ws, "projects", "proj-1", "OVERVIEW.md")}},
		{"node_modules write (not modules/)", "write", map[string]any{"path": "frontend/node_modules/pkg/index.js"}},
		{"normal bash write", "bash", map[string]any{"command": "echo hello > notes.md"}},
		{"read-only bash ls modules_data", "bash", map[string]any{"command": "ls -la modules_data/legal-practice"}},
		{"read-only bash cat modules_data", "bash", map[string]any{"command": "cat modules_data/legal-practice/cases.json"}},
		{"read tool on modules_data", "read", map[string]any{"path": "modules_data/legal-practice/cases.json"}},
		{"module_control direct", "module_control", map[string]any{"action": "call", "module_id": "legal-practice", "operation": "add_deadline"}},
		{"module_control mcp prefixed", "mcp__studio__module_control", map[string]any{"action": "list"}},
	}
	for _, tc := range allowedCalls {
		if block, reason := e.s.CheckModuleTamperGuard(tc.tool, tc.input); block {
			t.Errorf("%s: expected ALLOWED, got blocked (%s)", tc.name, reason)
		}
	}
}

func TestExtensionsModulesTabShowsActionsSkillBadgeAndTamperNote(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	e.s.RegisterModule(AgentLiteModule{
		ID:            "ops-sentinel",
		Name:          "运维巡检模块",
		Version:       "1.3.0",
		Description:   "集群健康巡检与值班排班",
		SkillName:     "ops-sentinel",
		SkillMarkdown: "# Ops Sentinel Skill\nUse module_control to run health checks.",
		Actions: []ModuleActionSpec{
			{Name: "check_health", Description: "Inspect cluster status", ReadOnly: true},
			{Name: "ack_alert", Description: "Acknowledge active alert"},
		},
	})

	e.s.openExtensionsTab("modules")
	settle(ct)
	txt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"运维巡检模块", "SKILL · ops-sentinel", "2 个原生动作", "check_health · RO", "ack_alert", "防篡改"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("Extensions -> Modules missing %q; got: %s", want, txt)
		}
	}
}
