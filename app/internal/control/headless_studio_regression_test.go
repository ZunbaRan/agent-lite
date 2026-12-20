package control

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/mcpserver"
	"agentlite/internal/modules"
	"agentlite/internal/modules/oabridge"
)

func TestDefaultPromptsMatchEmbeddedSystemMDFiles(t *testing.T) {
	sysBytes, err := os.ReadFile(filepath.Join("..", "..", "SYSTEM.md"))
	if err != nil {
		t.Fatalf("read ../../SYSTEM.md: %v", err)
	}
	wbBytes, err := os.ReadFile(filepath.Join("..", "..", "SYSTEM_WORKBENCH.md"))
	if err != nil {
		t.Fatalf("read ../../SYSTEM_WORKBENCH.md: %v", err)
	}
	if string(sysBytes) != DefaultSystemPrompt {
		t.Fatalf("DefaultSystemPrompt drifted from app/SYSTEM.md")
	}
	if string(wbBytes) != DefaultWorkbenchSystemPrompt {
		t.Fatalf("DefaultWorkbenchSystemPrompt drifted from app/SYSTEM_WORKBENCH.md")
	}
	for name, body := range map[string]string{
		"SYSTEM.md":           DefaultSystemPrompt,
		"SYSTEM_WORKBENCH.md": DefaultWorkbenchSystemPrompt,
	} {
		if strings.Contains(body, ".dc.html") {
			t.Fatalf("%s still contains stale .dc.html prompt reference", name)
		}
		if !strings.Contains(body, "docs") || !strings.Contains(body, "module:artifact-studio") {
			t.Fatalf("%s missing docs or module:artifact-studio guidance", name)
		}
	}
}

func TestHeadlessPromptFallbackArtifactServiceAndStudioEnableGate(t *testing.T) {
	dataDir := t.TempDir()
	wsDir := filepath.Join(dataDir, "workspace")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	h, err := NewHeadless(HeadlessOptions{
		DataDir:      dataDir,
		WorkspaceDir: wsDir,
		Isolated:     true,
		FakeAgent:    true,
	})
	if err != nil {
		t.Fatalf("NewHeadless: %v", err)
	}
	defer h.Close()

	// 1. Fresh isolated dataDir lacks <agentDir>/SYSTEM_WORKBENCH.md and SYSTEM.md,
	// yet buildHeadlessSystemPrompt must render the full Workbench & Main templates.
	wbPrompt := h.buildHeadlessSystemPrompt("wb-1", "workbench")
	for _, want := range []string{
		"Workbench (Workspace) Mode",
		"module:artifact-studio",
		"without external Chrome/Playwright screenshot loops",
	} {
		if !strings.Contains(wbPrompt, want) {
			t.Fatalf("workbench system prompt missing %q:\n%s", want, wbPrompt)
		}
	}
	mainPrompt := h.buildHeadlessSystemPrompt("main", "main")
	if !strings.Contains(mainPrompt, "module:artifact-studio") || strings.Contains(mainPrompt, "{{skills}}") {
		t.Fatalf("main system prompt did not expand template cleanly:\n%s", mainPrompt)
	}

	// 2. Verify Headless wires artifact.Service so send_file & artifact_manage succeed via MCP.
	sampleFile := filepath.Join(wsDir, "report.md")
	if err := os.WriteFile(sampleFile, []byte("# Headless Export\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	coreSrv, studioSrv, _ := h.mcpSrv.SessionServersForKind("wb-1", "workbench", wsDir)
	ctx := context.Background()

	ctCore, stCore := mcp.NewInMemoryTransports()
	if _, err := coreSrv.Connect(ctx, stCore, nil); err != nil {
		t.Fatalf("connect coreSrv: %v", err)
	}
	coreCli := mcp.NewClient(&mcp.Implementation{Name: "headless-reg-core", Version: "1.0"}, nil)
	coreSess, err := coreCli.Connect(ctx, ctCore, nil)
	if err != nil {
		t.Fatalf("connect coreCli: %v", err)
	}
	defer coreSess.Close()

	ctStudio, stStudio := mcp.NewInMemoryTransports()
	if _, err := studioSrv.Connect(ctx, stStudio, nil); err != nil {
		t.Fatalf("connect studioSrv: %v", err)
	}
	studioCli := mcp.NewClient(&mcp.Implementation{Name: "headless-reg-studio", Version: "1.0"}, nil)
	studioSess, err := studioCli.Connect(ctx, ctStudio, nil)
	if err != nil {
		t.Fatalf("connect studioCli: %v", err)
	}
	defer studioSess.Close()

	sendRes, err := studioSess.CallTool(ctx, &mcp.CallToolParams{
		Name: "send_file",
		Arguments: map[string]any{
			"path":    "report.md",
			"caption": "Exported report",
		},
	})
	if err != nil || sendRes.IsError {
		t.Fatalf("send_file failed in Headless mode: err=%v res=%+v", err, sendRes)
	}

	createArtRes, err := studioSess.CallTool(ctx, &mcp.CallToolParams{
		Name: "artifact_manage",
		Arguments: map[string]any{
			"action":  "create",
			"title":   "Spec",
			"kind":    "markdown",
			"content": "# Spec v1",
		},
	})
	if err != nil || createArtRes.IsError {
		t.Fatalf("artifact_manage(create) failed in Headless mode: err=%v res=%+v", err, createArtRes)
	}

	// 3. Verify skill_read("plugin:artifact-studio") succeeds when enabled, and both
	// skill_read & artifact_studio honor disabled state in modules/.registry/installed.json and modules/state.json.
	skRes, err := coreSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "skill_read",
		Arguments: map[string]any{"id": "plugin:artifact-studio"},
	})
	if err != nil || skRes.IsError {
		t.Fatalf("skill_read(plugin:artifact-studio) expected success, got err=%v res=%+v", err, skRes)
	}

	modDir := filepath.Join(wsDir, "modules")
	modState := modules.NewStateStore(modDir)
	if err := modState.SetInstalled(modules.InstalledRecord{
		ID:          oabridge.BuiltinModuleID,
		Version:     oabridge.BuiltinModuleVersion,
		Enabled:     false,
		SourceKind:  modules.SourceMarketplace,
		InstalledAt: time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SetInstalled(disabled): %v", err)
	}
	if h.IsArtifactStudioEnabled() {
		t.Fatalf("expected IsArtifactStudioEnabled() == false when installed.json has enabled:false")
	}
	if strings.Contains(h.buildHeadlessSystemPrompt("wb-1", "workbench"), "module:artifact-studio") {
		t.Fatalf("disabled artifact-studio must be omitted from headless system prompt")
	}
	disStudioRes, err := studioSess.CallTool(ctx, &mcp.CallToolParams{
		Name: "artifact_studio",
		Arguments: map[string]any{
			"action": "create",
			"type":   "docs",
			"title":  "Blocked Doc",
		},
	})
	if err != nil || !disStudioRes.IsError {
		t.Fatalf("expected artifact_studio to fail when disabled, got err=%v res=%+v", err, disStudioRes)
	}
	var blockedText string
	for _, c := range disStudioRes.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			blockedText += tc.Text
		}
	}
	if !strings.Contains(blockedText, mcpserver.StudioDisabledFallbackMessage) {
		t.Fatalf("expected StudioDisabledFallbackMessage, got %q", blockedText)
	}

	// Re-enable in installed.json, then disable via modules/state.json and verify gate still holds.
	if err := modState.SetEnabled(oabridge.BuiltinModuleID, true); err != nil {
		t.Fatalf("SetEnabled(true): %v", err)
	}
	if !h.IsArtifactStudioEnabled() {
		t.Fatalf("expected IsArtifactStudioEnabled() == true after re-enabling")
	}
	stateJSON, _ := json.Marshal(map[string]any{"artifact-studio": map[string]any{"enabled": false}})
	if err := os.WriteFile(filepath.Join(modDir, "state.json"), stateJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	if h.IsArtifactStudioEnabled() {
		t.Fatalf("expected IsArtifactStudioEnabled() == false when modules/state.json disables artifact-studio")
	}
}
