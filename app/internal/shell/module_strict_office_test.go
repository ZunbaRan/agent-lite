package shell

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/capability"
	"agentlite/internal/control"
	"agentlite/internal/mcpserver"
	"agentlite/internal/modules"
)

func TestStrictOfficeOptionalModule_InstallLifecycle_And_MCPClosedLoop(t *testing.T) {
	e := newEnv(t)
	t.Cleanup(func() { e.s.CloseModules() })

	mcpSrv := mcpserver.New(e.data, capability.New(), nil)
	t.Cleanup(func() { _ = mcpSrv.Close() })
	mcpSrv.SetModuleController(e.s)
	mcpSrv.SetSkillRuntime(e.s.agentDir, "", nil, nil)
	mcpSrv.SetArtifactStudio(e.s.ArtifactStudioServer(), e.s.OnStudioArtifactOpened)
	mcpSrv.SetStrictOfficeProvider(e.s.StrictOfficeServer, e.s.OnStrictOfficeOpened)

	wsDir := filepath.Join(t.TempDir(), "legal-ws")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessID := e.s.activeSessID()
	mcpSrv.SetAllowedRootsResolver(func(string) []string { return []string{wsDir} })
	_, studioSrv, _ := mcpSrv.SessionServersForKind(sessID, "workbench", wsDir)

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := studioSrv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect StudioMCP: %v", err)
	}
	cli := mcp.NewClient(&mcp.Implementation{Name: "strict-office-e2e", Version: "1.0"}, nil)
	cs, err := cli.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	defer cs.Close()

	// 1. Before installation: strict-office is NOT enabled by default (zero startup overhead).
	if e.s.IsStrictOfficeEnabled() {
		t.Fatal("expected strict-office to be optional (not enabled before .almod install)")
	}
	resPre, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "strict_office",
		Arguments: map[string]any{"action": "list"},
	})
	if err != nil || !resPre.IsError {
		t.Fatalf("expected strict_office to return disabled fallback before install, got err=%v res=%+v", err, resPre)
	}

	// 2. Build & install a lightweight strict-office .almod archive via standard verified Installer.
	exampleDir := filepath.Clean(filepath.Join("..", "..", "examples", "modules", "strict-office"))
	manifestRaw, err := os.ReadFile(filepath.Join(exampleDir, "module.json"))
	if err != nil {
		t.Fatalf("read example module.json: %v", err)
	}
	skillRaw, err := os.ReadFile(filepath.Join(exampleDir, "SKILL.md"))
	if err != nil {
		t.Fatalf("read example SKILL.md: %v", err)
	}
	indexHTMLRaw, err := os.ReadFile(filepath.Join(exampleDir, "web", "index.html"))
	if err != nil {
		t.Fatalf("read example web/index.html: %v", err)
	}

	almodPath := filepath.Join(t.TempDir(), "strict-office-1.0.0.almod")
	zfFile, err := os.Create(almodPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zfFile)
	writeEntry := func(name string, body []byte) {
		w, cErr := zw.Create(name)
		if cErr != nil {
			t.Fatal(cErr)
		}
		if _, wErr := w.Write(body); wErr != nil {
			t.Fatal(wErr)
		}
	}
	writeEntry("module.json", manifestRaw)
	writeEntry("SKILL.md", skillRaw)
	writeEntry("web/index.html", indexHTMLRaw)
	writeEntry("web/office-dist/docs/index.html", []byte(`<!doctype html><html><head></head><body><div id="root"></div></body></html>`))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = zfFile.Close()

	modDir := e.s.modulesDir()
	stateStore := modules.NewStateStore(modDir)
	inst := modules.NewInstaller(modDir, e.s.modulesDataRoot(), control.AppVersion, e.s.builtinModuleIDSet(), stateStore)
	if _, err := inst.InstallFromArchive(almodPath, modules.InstallOptions{ExpectedID: "strict-office"}); err != nil {
		t.Fatalf("InstallFromArchive(strict-office): %v", err)
	}
	e.s.moduleRegistry().ReloadFromDisk(modDir)
	e.s.syncModuleSkills()

	if !e.s.IsStrictOfficeEnabled() {
		t.Fatal("expected strict-office enabled immediately after .almod installation")
	}
	if skID, skBody, ok := e.s.ReadModuleSkill("strict-office"); !ok || skID != "strict-office" || !strings.Contains(skBody, "annotate_docx") {
		t.Fatalf("expected strict-office SKILL.md exposed via ReadModuleSkill, ok=%v id=%q", ok, skID)
	}

	// 3. Exercise full MCP flow: create .docx -> annotate_docx -> delta_check -> delta -> inspect.
	resCreate, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "strict_office",
		Arguments: map[string]any{
			"action": "create",
			"kind":   "docs",
			"title":  "跨境并购补充协议",
		},
	})
	if err != nil || resCreate.IsError {
		t.Fatalf("strict_office(create) failed: err=%v res=%+v", err, resCreate)
	}
	var created map[string]any
	rawCreated, _ := json.Marshal(resCreate.StructuredContent)
	_ = json.Unmarshal(rawCreated, &created)
	fileID, _ := created["id"].(string)
	if fileID == "" {
		t.Fatalf("missing created file id: %s", string(rawCreated))
	}

	resAnn, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "strict_office",
		Arguments: map[string]any{
			"action":  "annotate_docx",
			"file_id": fileID,
			"annotations": []map[string]any{
				{
					"anchor_quote": "跨境并购补充协议",
					"author":       "Agent Lite",
					"text":         "建议在第 1 条明确交割先决条件与外汇审批时限。",
				},
			},
		},
	})
	if err != nil || resAnn.IsError {
		t.Fatalf("strict_office(annotate_docx) failed: err=%v res=%+v", err, resAnn)
	}

	resInspect, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "strict_office",
		Arguments: map[string]any{
			"action":        "inspect",
			"file_id":       fileID,
			"docx_comments": true,
		},
	})
	if err != nil || resInspect.IsError {
		t.Fatalf("strict_office(inspect) failed: err=%v res=%+v", err, resInspect)
	}
	rawInspect, _ := json.Marshal(resInspect.StructuredContent)
	if !strings.Contains(string(rawInspect), "交割先决条件") {
		t.Fatalf("expected native Word annotation in inspect output, got %s", string(rawInspect))
	}

	resDelta, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "strict_office",
		Arguments: map[string]any{
			"action":    "delta",
			"file_id":   fileID,
			"mark_read": true,
		},
	})
	if err != nil || resDelta.IsError {
		t.Fatalf("strict_office(delta) failed: err=%v res=%+v", err, resDelta)
	}

	// 4. Disabling strict-office tears down server & blocks tool calls cleanly.
	e.s.moduleRegistry().SetEnabled("strict-office", false)
	resAfterDisable, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "strict_office",
		Arguments: map[string]any{"action": "list"},
	})
	if err != nil || !resAfterDisable.IsError {
		t.Fatalf("expected strict_office to fail after disabling module, got err=%v res=%+v", err, resAfterDisable)
	}

	// 5. Verify packaged marketplace/packages/strict-office-1.0.0.almod if built on disk.
	mktIndexPath := filepath.Clean(filepath.Join("..", "..", "..", "marketplace", "index.json"))
	mktPkgPath := filepath.Clean(filepath.Join("..", "..", "..", "marketplace", "packages", "strict-office-1.0.0.almod"))
	if pkgBytes, pErr := os.ReadFile(mktPkgPath); pErr == nil {
		if int64(len(pkgBytes)) > modules.MaxArchiveBytes {
			t.Fatalf("strict-office .almod (%d B) exceeds MaxArchiveBytes (%d B)", len(pkgBytes), modules.MaxArchiveBytes)
		}
		sum := sha256.Sum256(pkgBytes)
		gotSHA := hex.EncodeToString(sum[:])
		idxRaw, iErr := os.ReadFile(mktIndexPath)
		if iErr != nil {
			t.Fatalf("read marketplace/index.json: %v", iErr)
		}
		if !strings.Contains(string(idxRaw), gotSHA) {
			t.Fatalf("marketplace/index.json missing expected sha256 %s for strict-office-1.0.0.almod", gotSHA)
		}
	}
}
