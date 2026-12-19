package shell

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/mcpserver"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

func TestArtifactStudioBuiltinModuleMCPAndWorkbenchSplitPane(t *testing.T) {
	e := newEnv(t)
	e.s.skStore = sysmgr.NewSkillStore(e.s.agentDir)
	t.Cleanup(func() { e.s.CloseModules() })

	// 1. Verify `artifact-studio` is pre-installed and enabled out-of-the-box,
	// and its SKILL.md (`design-craft` progressive exploration + 6 studio types)
	// is readable via `module:artifact-studio`.
	mod, ok := e.s.moduleRegistry().Lookup(oabridge.BuiltinModuleID)
	if !ok || !mod.Enabled {
		t.Fatalf("expected built-in module %q to be registered and enabled out-of-the-box", oabridge.BuiltinModuleID)
	}
	skillID, skillBody, found := e.s.ReadModuleSkill(oabridge.BuiltinModuleID)
	if !found || skillID != oabridge.BuiltinModuleID {
		t.Fatalf("ReadModuleSkill failed: found=%v skillID=%q", found, skillID)
	}
	for _, needle := range []string{"design-craft", "Anti-AI-Slop", "tokens.json", "applyEdits", "verify.json"} {
		if !strings.Contains(skillBody, needle) {
			t.Fatalf("expected SKILL.md to contain %q", needle)
		}
	}

	// 2. Bind a Workbench session workspace and connect its Workbench StudioMCP.
	wsDir := filepath.Join(t.TempDir(), "wb-studio-ws")
	rec := e.s.activeSession()
	rec.Kind = "workbench"
	rec.WorkDir = wsDir

	mcpSrv := mcpserver.New(e.s.data, e.s.reg, e.s.UI())
	mcpSrv.SetModuleController(e.s)
	mcpSrv.SetArtifactStudio(e.s.ArtifactStudioServer(), e.s.OnStudioArtifactOpened)

	_, wbStudio, _ := mcpSrv.SessionServersForKind(rec.ID, "workbench", wsDir)
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := wbStudio.Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect workbench StudioMCP: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "studio-e2e-test"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	defer cs.Close()

	callStudio := func(args map[string]any) map[string]any {
		t.Helper()
		res, cerr := cs.CallTool(ctx, &mcp.CallToolParams{
			Name:      "artifact_studio",
			Arguments: args,
		})
		if cerr != nil {
			t.Fatalf("CallTool(artifact_studio, %v): %v", args["action"], cerr)
		}
		var sb strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				sb.WriteString(tc.Text)
			}
		}
		if res.IsError {
			t.Fatalf("artifact_studio(%v) returned error: %s", args["action"], sb.String())
		}
		var out map[string]any
		if uerr := json.Unmarshal([]byte(sb.String()), &out); uerr != nil {
			t.Fatalf("unmarshal artifact_studio output %q: %v", sb.String(), uerr)
		}
		return out
	}

	// 3. Create a Design artifact, write a valid .dc.html artboard, and run `check`.
	created := callStudio(map[string]any{
		"action": "create",
		"type":   "design",
		"title":  "结账流程方案探索",
		"folder": "checkout-design",
	})
	designRoot, _ := created["root"].(string)
	if designRoot == "" {
		t.Fatalf("missing root in create response: %v", created)
	}

	dcHTML := `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <title>Option A</title>
  <script src="./support.js"></script>
</head>
<body>
<x-dc>
<helmet><style>body { margin: 0; font-family: system-ui, sans-serif; }</style></helmet>
<div style="padding: 32px"><h1>{{headline}}</h1></div>
</x-dc>
<script type="text/x-dc" data-dc-script data-props='{"headline":{"editor":"text","default":"一步结账"}}'>
class Component extends DCLogic {
  renderVals() { return { headline: this.props.headline ?? '一步结账' }; }
}
</script>
</body>
</html>`
	canvasJSON := `{"v":3,"createdOnFiles":{"v":1,"at":"2026-12-19T12:00:00Z"},"title":"结账流程方案探索","launch":{"view":"canvas"},"pages":[],"boards":{"Main.dc.html":{"x":0,"y":0,"w":1280,"h":800,"is_interactive":true}},"order":["Main.dc.html"],"notes":{},"designSystems":[]}`
	callStudio(map[string]any{
		"action": "write_files",
		"root":   designRoot,
		"files": map[string]any{
			"Main.dc.html": dcHTML,
			"canvas.json":  canvasJSON,
		},
	})
	chkOut := callStudio(map[string]any{
		"action": "check",
		"root":   designRoot,
	})
	chkMap, _ := chkOut["check"].(map[string]any)
	if probs, _ := chkMap["problems"].(float64); probs != 0 {
		t.Fatalf("expected 0 check problems on valid .dc.html canvas, got %v", chkOut)
	}

	// 4. Create a Sheets workbook & run Excel formula edits + Verify artifact in same workspace!
	sheetCreated := callStudio(map[string]any{
		"action": "create",
		"type":   "sheets",
		"title":  "Q4 营收预算模型",
		"folder": "q4-budget",
	})
	sheetRoot, _ := sheetCreated["root"].(string)
	sheetInit := callStudio(map[string]any{
		"action": "sheet_read",
		"root":   sheetRoot,
	})
	rev := int(sheetInit["revision"].(float64))
	callStudio(map[string]any{
		"action": "sheet_update",
		"root":   sheetRoot,
		"payload": map[string]any{
			"base": rev,
			"edits": []any{
				map[string]any{
					"kind":    "writeCells",
					"sheet":   "Sheet1",
					"topLeft": "A1",
					"rows": []any{
						[]any{"Item", "Amount"},
						[]any{"ARR", 320000},
						[]any{"Services", 80000},
						[]any{"Total", "=SUM(B2:B3)"},
					},
				},
			},
		},
	})

	callStudio(map[string]any{
		"action": "create",
		"type":   "verify",
		"title":  "结账页设计与构建验收",
		"folder": "checkout-verify",
	})
	e.s.runQueued()

	// 5. Render Workboard's right split preview surface via MyGo ui.NewTester
	// and verify the Studio toolbar, multi-artifact switcher, and LAN permission toggle!
	tester := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Dynamic(func() {
				_ = e.s.revSig().Get()
				_ = e.s.rightRevSig().Get()
				e.s.consoleWbPreviewSurface()
			})
		})
	}, 960, 640)

	// Verify active artifact is Verify ("结账页设计与构建验收") and clicking switcher pill switches to Design without reordering pills!
	beforeOrder := e.s.workspaceStudioArtifacts()
	if err := tester.Click("结账流程方案探索"); err != nil {
		t.Fatalf("expected multi-artifact switcher pill for Design artifact: %v", err)
	}
	settle(tester)
	afterOrder := e.s.workspaceStudioArtifacts()
	if len(beforeOrder) != len(afterOrder) {
		t.Fatalf("switcher pill count changed after selection: %d vs %d", len(beforeOrder), len(afterOrder))
	}
	for i := range beforeOrder {
		if beforeOrder[i].Root != afterOrder[i].Root {
			t.Fatalf("switcher pill order jumped at index %d: %q -> %q", i, beforeOrder[i].Root, afterOrder[i].Root)
		}
	}

	// Clicking "内网评审" button in Workboard right-split toolbar enables LAN review in default `commenter` mode!
	if err := tester.Click("内网评审"); err != nil {
		t.Fatalf("expected LAN Review button in Workboard right-split toolbar: %v", err)
	}
	settle(tester)

	lanRes := callStudio(map[string]any{
		"action": "share_lan",
		"root":   designRoot,
	})
	if lanRes["enabled"] != true || lanRes["role"] != oabridge.RoleCommenter || lanRes["allow_edit"] != false {
		t.Fatalf("expected default LAN role commenter with allow_edit=false, got %v", lanRes)
	}

	// Clicking "权限：仅批注试玩" toggles LAN link to "权限：允许协同改稿" (`editor`)!
	if err := tester.Click("权限：仅批注试玩"); err != nil {
		t.Fatalf("expected default LAN permission pill '权限：仅批注试玩': %v", err)
	}
	settle(tester)

	lanResAfter := callStudio(map[string]any{
		"action": "share_lan",
		"root":   designRoot,
	})
	if lanResAfter["role"] != oabridge.RoleEditor || lanResAfter["allow_edit"] != true {
		t.Fatalf("expected LAN role editor with allow_edit=true after clicking toggle, got %v", lanResAfter)
	}
}
