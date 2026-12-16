package mcpserver

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/store"
	"agentlite/internal/sysmgr"
)

type stubModuleCtrl struct {
	calledOps []string
	opened    bool
}

func (m *stubModuleCtrl) ListModules() []ModuleSummary {
	return []ModuleSummary{{
		ID:        "demo-mod",
		Name:      "Demo Mod",
		Version:   "1.0.0",
		SkillName: "demo-mod",
		Pages:     []ModulePageInfo{{ID: "main", Title: "Main"}},
		Actions: []ModuleActionInfo{
			{Name: "read_info", Description: "Read only", ReadOnly: true},
			{Name: "mutate_item", Description: "Write op", ReadOnly: false},
		},
	}}
}

func (m *stubModuleCtrl) CallModuleAction(_ context.Context, modID, op string, _ map[string]any) (ModuleActionOutput, error) {
	m.calledOps = append(m.calledOps, modID+":"+op)
	return ModuleActionOutput{OK: true, Message: "ok:" + op}, nil
}

func (m *stubModuleCtrl) OpenModulePage(_, _ string) error {
	m.opened = true
	return nil
}

func (m *stubModuleCtrl) OpenModuleProject(_ string) error {
	m.opened = true
	return nil
}

func (m *stubModuleCtrl) ModuleSkillPromptSnippet() string { return "demo snippet" }

func (m *stubModuleCtrl) ReadModuleSkill(id string) (string, string, bool) {
	if id == "demo-mod" {
		return "demo-mod", "# Demo Mod Bundled Skill\nUse module_control.", true
	}
	return "", "", false
}

func (m *stubModuleCtrl) ModuleSkillCatalogSection() string {
	return "\nInstalled Modules (read-only via module_control):\n- module:demo-mod (Demo Mod): Demo skill\n"
}

func connectInMemMCP(t *testing.T, srv *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(context.Background(), st, nil); err != nil {
		t.Fatalf("connect server: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client"}, nil)
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func callTextTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String(), res.IsError
}

func TestModuleControlWorkerBoundariesAndVirtualSkillRead(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	data, err := apps.Open(dir, time.Now)
	if err != nil {
		t.Fatalf("apps.Open: %v", err)
	}
	reg := capability.New()
	srv := New(data, reg, &fakeUI{})
	agentDir := t.TempDir()
	srv.SetSkillRuntime(agentDir, "", nil, nil)
	ctrl := &stubModuleCtrl{}
	srv.SetModuleController(ctrl)

	// Save a user-authored skill with the exact same bare ID ("demo-mod").
	skStore := sysmgr.NewSkillStore(agentDir)
	if _, err := skStore.Save("demo-mod", "# User Custom Skill\nKeep my custom rules."); err != nil {
		t.Fatalf("save user skill: %v", err)
	}

	// 1. Background worker MCP boundaries on module_control
	workerCS := connectInMemMCP(t, srv.WorkerMCP())

	if out, isErr := callTextTool(t, workerCS, "module_control", map[string]any{"action": "list"}); isErr || !strings.Contains(out, "demo-mod") {
		t.Fatalf("worker list failed: isErr=%v out=%s", isErr, out)
	}
	if out, isErr := callTextTool(t, workerCS, "module_control", map[string]any{
		"action": "call", "module_id": "demo-mod", "operation": "read_info",
	}); isErr || !strings.Contains(out, "ok:read_info") {
		t.Fatalf("worker read-only action should succeed: isErr=%v out=%s", isErr, out)
	}
	if out, isErr := callTextTool(t, workerCS, "module_control", map[string]any{
		"action": "call", "module_id": "demo-mod", "operation": "mutate_item",
	}); !isErr || !strings.Contains(out, "read-only") {
		t.Fatalf("worker write action must be rejected: isErr=%v out=%s", isErr, out)
	}
	if out, isErr := callTextTool(t, workerCS, "module_control", map[string]any{
		"action": "open_page", "module_id": "demo-mod",
	}); !isErr {
		t.Fatalf("worker open_page must be rejected: out=%s", out)
	}
	if out, isErr := callTextTool(t, workerCS, "module_control", map[string]any{
		"action": "open_project", "project_id": "p1",
	}); !isErr {
		t.Fatalf("worker open_project must be rejected: out=%s", out)
	}
	if ctrl.opened {
		t.Fatalf("worker must never trigger UI open calls")
	}

	// 2. Virtual `module:` skill namespace never collides with user skills.
	coreCS := connectInMemMCP(t, srv.CoreMCP())

	listOut, isErr := callTextTool(t, coreCS, "skill_read", map[string]any{"id": ""})
	if isErr || !strings.Contains(listOut, "module:demo-mod") {
		t.Fatalf("skill_read catalog missing module:demo-mod: isErr=%v out=%s", isErr, listOut)
	}
	// Bare ID reads user's skill (never clobbered).
	userOut, isErr := callTextTool(t, coreCS, "skill_read", map[string]any{"id": "demo-mod"})
	if isErr || !strings.Contains(userOut, "User Custom Skill") {
		t.Fatalf("bare skill_read should return user skill, got isErr=%v out=%s", isErr, userOut)
	}
	// Namespaced module:demo-mod reads the bundled module skill directly.
	modOut, isErr := callTextTool(t, coreCS, "skill_read", map[string]any{"id": "module:demo-mod"})
	if isErr || !strings.Contains(modOut, "Demo Mod Bundled Skill") {
		t.Fatalf("module: skill_read failed: isErr=%v out=%s", isErr, modOut)
	}
}
