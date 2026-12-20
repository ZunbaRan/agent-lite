package shell

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/artifact"
	"agentlite/internal/mcpserver"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

func setupDualLayerWorkbenchTestEnv(t *testing.T) (*env, string, *mcp.ClientSession, *mcp.ClientSession) {
	t.Helper()
	e := viewerEnv(t)
	e.s.skStore = sysmgr.NewSkillStore(e.s.agentDir)
	t.Cleanup(func() { e.s.CloseModules() })

	wsDir := filepath.Join(t.TempDir(), "dual-layer-ws")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := e.s.activeSession()
	rec.Kind = "workbench"
	rec.WorkDir = wsDir

	mcpSrv := mcpserver.New(e.s.data, e.s.reg, e.s.UI())
	mcpSrv.SetArtifactService(e.s.artifactSvc)
	mcpSrv.SetModuleController(e.s)
	mcpSrv.SetArtifactStudio(e.s.ArtifactStudioServer(), e.s.OnStudioArtifactOpened)

	wbCore, wbStudio, _ := mcpSrv.SessionServersForKind(rec.ID, "workbench", wsDir)
	ctx := context.Background()

	coreCT, coreST := mcp.NewInMemoryTransports()
	if _, err := wbCore.Connect(ctx, coreST, nil); err != nil {
		t.Fatalf("connect workbench CoreMCP: %v", err)
	}
	coreClient := mcp.NewClient(&mcp.Implementation{Name: "dual-layer-core-test"}, nil)
	coreCS, err := coreClient.Connect(ctx, coreCT, nil)
	if err != nil {
		t.Fatalf("connect core client: %v", err)
	}
	t.Cleanup(func() { _ = coreCS.Close() })

	studioCT, studioST := mcp.NewInMemoryTransports()
	if _, err := wbStudio.Connect(ctx, studioST, nil); err != nil {
		t.Fatalf("connect workbench StudioMCP: %v", err)
	}
	studioClient := mcp.NewClient(&mcp.Implementation{Name: "dual-layer-studio-test"}, nil)
	studioCS, err := studioClient.Connect(ctx, studioCT, nil)
	if err != nil {
		t.Fatalf("connect studio client: %v", err)
	}
	t.Cleanup(func() { _ = studioCS.Close() })

	return e, wsDir, coreCS, studioCS
}

func callMCPToolRaw(t *testing.T, cs *mcp.ClientSession, toolName string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      toolName,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s, %v): %v", toolName, args, err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String(), res.IsError
}

func TestArtifactDualLayer_DisableExtensionFallsBackToBaseNative(t *testing.T) {
	e, wsDir, coreCS, studioCS := setupDualLayerWorkbenchTestEnv(t)

	// 1. Pre-create a Studio folder on disk while enabled so we verify disabling
	// suppresses even already-existing Studio folders on disk and active selections.
	if !e.s.isArtifactStudioEnabled() {
		t.Fatal("expected artifact-studio to be enabled by default")
	}
	rawCreate, isErr := callMCPToolRaw(t, studioCS, "artifact_studio", map[string]any{
		"action": "create",
		"type":   "design",
		"title":  "首页改版画布",
		"folder": "homepage-design",
	})
	if isErr {
		t.Fatalf("unexpected create error while enabled: %s", rawCreate)
	}
	e.s.runQueued()
	if _, _, ok := e.s.activeStudioArtifactForWorkbench(); !ok {
		t.Fatal("expected activeStudioArtifactForWorkbench() == true while enabled")
	}

	// 2. Disable `artifact-studio` in moduleRegistry.
	e.s.moduleRegistry().SetEnabled(oabridge.BuiltinModuleID, false)
	if e.s.isArtifactStudioEnabled() {
		t.Fatal("expected isArtifactStudioEnabled() == false after disabling module")
	}
	if list := e.s.workspaceStudioArtifacts(); len(list) != 0 {
		t.Fatalf("expected workspaceStudioArtifacts() to return empty when disabled, got %v", list)
	}
	if _, _, ok := e.s.activeStudioArtifactForWorkbench(); ok {
		t.Fatal("expected activeStudioArtifactForWorkbench() == false when disabled even with Studio folder on disk")
	}
	if wvCount := len(e.s.studioState().webviews); wvCount != 0 {
		t.Fatalf("expected 0 Studio WebViews mounted when disabled, got %d", wvCount)
	}

	// 3. `artifact_studio` MCP tool returns clean fallback guidance pointing to native `artifact_manage` / `artifact_comment`.
	for _, act := range []string{"list", "create"} {
		out, bad := callMCPToolRaw(t, studioCS, "artifact_studio", map[string]any{
			"action": act,
			"type":   "sheets",
			"title":  "ShouldNotCreate",
		})
		if !bad || !strings.Contains(out, "artifact-studio 扩展模块当前未启用") || !strings.Contains(out, "artifact_manage") {
			t.Fatalf("expected clean fallback guidance for action=%s when disabled, got isErr=%v out=%q", act, bad, out)
		}
	}

	// 4. Base Native Layer (`Artifacts v2`: `artifact_manage` create/read/update/diff + Office `.docx`/`.xlsx`/`.pptx`) works 100%!
	_ = coreCS
	createJSON, bad := callMCPToolRaw(t, studioCS, "artifact_manage", map[string]any{
		"action":  "create",
		"kind":    "markdown",
		"title":   "spec.md",
		"content": "# Base Spec\n\nVersion one.\n",
	})
	if bad {
		t.Fatalf("artifact_manage create failed while studio disabled: %s", createJSON)
	}
	var createdMeta map[string]any
	if err := json.Unmarshal([]byte(createJSON), &createdMeta); err != nil {
		t.Fatalf("unmarshal artifact_manage create: %v (%s)", err, createJSON)
	}
	artID, _ := createdMeta["artifact_id"].(string)
	rev1ID, _ := createdMeta["revision_id"].(string)
	if artID == "" || rev1ID == "" {
		t.Fatalf("missing artifact_id or revision_id: %v", createdMeta)
	}

	readText, bad := callMCPToolRaw(t, studioCS, "artifact_manage", map[string]any{
		"action":      "read",
		"artifact_id": artID,
	})
	if bad || !strings.Contains(readText, "Version one.") {
		t.Fatalf("artifact_manage read failed: isErr=%v out=%q", bad, readText)
	}

	updJSON, bad := callMCPToolRaw(t, studioCS, "artifact_manage", map[string]any{
		"action":               "update",
		"artifact_id":          artID,
		"expected_revision_id": rev1ID,
		"content":              "# Base Spec\n\nVersion two updated.\n",
	})
	if bad {
		t.Fatalf("artifact_manage update failed: %s", updJSON)
	}
	versions, err := e.s.artifactSvc.Versions(artID)
	if err != nil || len(versions) != 2 {
		t.Fatalf("expected 2 revisions in native Artifacts v2 chain, got err=%v len=%d", err, len(versions))
	}

	// Verify native Office parsing (.docx, .xlsx, .pptx) and native Workbench ArtifactViewer rendering with zero Studio button/chrome.
	xlsxBytes := viewerArchive(t, map[string]string{
		"xl/workbook.xml":            `<workbook><sheets><sheet name="Metrics" id="a"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="a" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   `<worksheet><sheetData><row><c r="A1" t="inlineStr"><is><t>KPI</t></is></c><c r="B1"><v>99</v></c></row></sheetData></worksheet>`,
	})
	docxBytes := viewerArchive(t, map[string]string{
		"word/document.xml": `<document><body><p><pPr><pStyle val="Heading1"/></pPr><r><t>Native Word Title</t></r></p><p><r><t>Offline base layer paragraph.</t></r></p></body></document>`,
	})
	pptxBytes := viewerArchive(t, map[string]string{
		"ppt/presentation.xml":            `<presentation><sldIdLst><sldId id="b"/></sldIdLst></presentation>`,
		"ppt/_rels/presentation.xml.rels": `<Relationships><Relationship Id="b" Target="slides/slide1.xml"/></Relationships>`,
		"ppt/slides/slide1.xml":           `<sld><sp><txBody><p><r><t>Quarterly Slide</t></r></p></txBody></sp></sld>`,
	})
	if o := parseArtifactOffice("docx", docxBytes); o.err != nil || len(o.document.Paragraphs) < 2 {
		t.Fatalf("parseArtifactOffice(docx) failed: err=%v paras=%d", o.err, len(o.document.Paragraphs))
	}
	if o := parseArtifactOffice("xlsx", xlsxBytes); o.err != nil || len(o.sheets) != 1 {
		t.Fatalf("parseArtifactOffice(xlsx) failed: err=%v sheets=%d", o.err, len(o.sheets))
	}
	if o := parseArtifactOffice("pptx", pptxBytes); o.err != nil || len(o.slides) != 1 {
		t.Fatalf("parseArtifactOffice(pptx) failed: err=%v slides=%d", o.err, len(o.slides))
	}

	mdPath := filepath.Join(wsDir, "notes.md")
	if err := os.WriteFile(mdPath, []byte("# Native Markdown\n\nClean base viewer."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.s.artifacts().Open(OpenArtifactIntent{Path: mdPath, Origin: "files"}); err != nil {
		t.Fatalf("open single .md while studio disabled: %v", err)
	}
	tester := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Dynamic(func() {
				_ = e.s.revSig().Get()
				_ = e.s.rightRevSig().Get()
				e.s.consoleWbPreviewSurface()
			})
		})
	}, 720, 640)
	settle(tester)
	if tester.HasText("转入工坊共创") || tester.HasText("Open in Studio") {
		t.Fatalf("expected '转入工坊共创' button to be hidden when artifact-studio is disabled, got texts=%v", tester.Texts())
	}
	if tester.HasText("当前工作区包含交互工坊画布：") {
		t.Fatalf("expected Studio workspace jump banner to be hidden when disabled, got texts=%v", tester.Texts())
	}
}

func TestArtifactDualLayer_SingleFileIsolationAndOneWayStudioUpgrade(t *testing.T) {
	e, wsDir, _, studioCS := setupDualLayerWorkbenchTestEnv(t)

	// Pre-create an active Studio project in the workspace so `preferStudio` starts true.
	if out, bad := callMCPToolRaw(t, studioCS, "artifact_studio", map[string]any{
		"action": "create",
		"type":   "whiteboard",
		"title":  "架构白板",
		"folder": "arch-board",
	}); bad {
		t.Fatalf("create studio whiteboard: %s", out)
	}
	e.s.runQueued()
	if _, _, ok := e.s.activeStudioArtifactForWorkbench(); !ok {
		t.Fatal("expected Studio whiteboard to be active initially")
	}

	// Opening ANY single file (.md, .docx, .xlsx, .pptx, .html, .csv) in native Artifacts v2
	// must NEVER be hijacked by Studio — Workbench immediately yields focus to native ArtifactViewer!
	xlsxBytes := viewerArchive(t, map[string]string{
		"xl/workbook.xml":            `<workbook><sheets><sheet name="Revenue" id="a"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="a" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   `<worksheet><sheetData><row><c r="A1" t="inlineStr"><is><t>Product</t></is></c><c r="B1"><v>420</v></c></row></sheetData></worksheet>`,
	})
	docxBytes := viewerArchive(t, map[string]string{
		"word/document.xml": `<document><body><p><pPr><pStyle val="Heading1"/></pPr><r><t>Contract Draft</t></r></p><p><r><t>Clause 1.</t></r></p></body></document>`,
	})
	pptxBytes := viewerArchive(t, map[string]string{
		"ppt/presentation.xml":            `<presentation><sldIdLst><sldId id="b"/></sldIdLst></presentation>`,
		"ppt/_rels/presentation.xml.rels": `<Relationships><Relationship Id="b" Target="slides/slide1.xml"/></Relationships>`,
		"ppt/slides/slide1.xml":           `<sld><sp><txBody><p><r><t>Deck Overview</t></r></p></txBody></sp></sld>`,
	})

	singleFiles := []struct {
		name           string
		raw            []byte
		wantStudioBtn  bool
	}{
		{"readme.md", []byte("# Architecture\n\nSingle markdown file.\n"), true},
		{"agreement.docx", docxBytes, true},
		{"revenue.xlsx", xlsxBytes, true},
		{"metrics.csv", []byte("Region,ARR\nAPAC,1280\nEMEA,960\n"), true},
		{"roadmap.pptx", pptxBytes, false},
		{"preview.html", []byte("<!doctype html><html><body><h1>Hello</h1></body></html>"), false},
	}

	tester := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Dynamic(func() {
				_ = e.s.revSig().Get()
				_ = e.s.rightRevSig().Get()
				e.s.consoleWbPreviewSurface()
			})
		})
	}, 760, 640)

	for _, sf := range singleFiles {
		// Re-enable preferStudio before each single-file open to prove every open resets it cleanly.
		e.s.SetStudioPreference(e.s.activeSessID(), true)
		fpath := filepath.Join(wsDir, sf.name)
		if err := os.WriteFile(fpath, sf.raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := e.s.artifacts().Open(OpenArtifactIntent{Path: fpath, Origin: "files"}); err != nil {
			t.Fatalf("open single file %s: %v", sf.name, err)
		}
		if _, _, ok := e.s.activeStudioArtifactForWorkbench(); ok {
			t.Fatalf("Studio hijacked single file %s instead of yielding to native ArtifactViewer", sf.name)
		}
		settle(tester)
		hasBtn := tester.HasText("转入工坊共创")
		if hasBtn != sf.wantStudioBtn {
			t.Fatalf("file %s: HasText('转入工坊共创')=%v, want %v (texts=%v)", sf.name, hasBtn, sf.wantStudioBtn, tester.Texts())
		}
	}

	// Promote single CSV file to Studio Sheets via one-way upgrade and verify original CSV + revision history remain untouched!
	csvPath := filepath.Join(wsDir, "metrics.csv")
	origCSVBytes, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.artifacts().Open(OpenArtifactIntent{Path: csvPath, Origin: "files"}); err != nil {
		t.Fatal(err)
	}
	csvDoc := e.s.artifacts().board.doc
	origRevs, err := e.s.artifactSvc.Versions(csvDoc.meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	settle(tester)
	if err := tester.Click("转入工坊共创"); err != nil {
		t.Fatalf("click '转入工坊共创' on CSV: %v", err)
	}
	e.s.runQueued()
	settle(tester)

	studioRes, _, ok := e.s.activeStudioArtifactForWorkbench()
	if !ok || studioRes.Type != oabridge.TypeSheets || !strings.HasPrefix(filepath.Base(studioRes.Root), "studio-metrics") {
		t.Fatalf("expected active derived studio-metrics sheets project, got ok=%v res=%+v", ok, studioRes)
	}
	sheetData, err := e.s.ArtifactStudioServer().AgentSheetRead(studioRes.Root, map[string]any{
		"kind":  "readCells",
		"sheet": "Sheet1",
		"range": "A1:B3",
	}, nil)
	if err != nil {
		t.Fatalf("AgentSheetRead on derived sheets project: %v", err)
	}
	rawSheetJSON, _ := json.Marshal(sheetData)
	if !strings.Contains(string(rawSheetJSON), "APAC") || !strings.Contains(string(rawSheetJSON), "1280") {
		t.Fatalf("expected derived Studio Sheets to contain CSV cells APAC / 1280, got %s", string(rawSheetJSON))
	}

	// Verify original CSV file on disk and native SQLite revision history are untouched!
	afterCSVBytes, err := os.ReadFile(csvPath)
	if err != nil || string(afterCSVBytes) != string(origCSVBytes) {
		t.Fatalf("original CSV file was mutated: %q vs %q", string(afterCSVBytes), string(origCSVBytes))
	}
	afterRevs, err := e.s.artifactSvc.Versions(csvDoc.meta.ID)
	if err != nil || len(afterRevs) != len(origRevs) || afterRevs[0].ID != origRevs[0].ID {
		t.Fatalf("original Artifacts v2 revision chain changed: before=%v after=%v", origRevs, afterRevs)
	}

	// Clicking "返回文件预览" switches right back to the untouched single-file viewer!
	if err := tester.Click("返回文件预览"); err != nil {
		t.Fatalf("expected '返回文件预览' button in derived Studio toolbar: %v", err)
	}
	settle(tester)
	if _, _, active := e.s.activeStudioArtifactForWorkbench(); active {
		t.Fatal("expected '返回文件预览' to return focus to native single-file ArtifactViewer")
	}

	// Promote single `.md` file (with 2 revisions in native Artifacts v2) -> separate `studio-readme` `docs` folder!
	mdPath := filepath.Join(wsDir, "readme.md")
	if err := e.s.artifacts().Open(OpenArtifactIntent{Path: mdPath, Origin: "files"}); err != nil {
		t.Fatal(err)
	}
	mdDoc := e.s.artifacts().board.doc
	mdV2Content := "# Architecture\n\nSingle markdown file v2 with milestone table.\n\n| Phase | Owner |\n| --- | --- |\n| Core | Team A |\n"
	mdDoc.live.buffer.Set(mdV2Content)
	if err := e.s.artifacts().commit(mdDoc, ""); err != nil {
		t.Fatalf("commit v2 of single .md artifact: %v", err)
	}
	mdRevsBefore, err := e.s.artifactSvc.Versions(mdDoc.meta.ID)
	if err != nil || len(mdRevsBefore) != 2 {
		t.Fatalf("expected 2 native revisions before promotion, got err=%v len=%d", err, len(mdRevsBefore))
	}
	origMDBytes, err := os.ReadFile(mdPath)
	if err != nil {
		t.Fatal(err)
	}

	settle(tester)
	if err := tester.Click("转入工坊共创"); err != nil {
		t.Fatalf("click '转入工坊共创' on .md: %v", err)
	}
	e.s.runQueued()
	settle(tester)

	mdStudioRes, _, ok := e.s.activeStudioArtifactForWorkbench()
	if !ok || mdStudioRes.Type != oabridge.TypeDocs || !strings.HasPrefix(filepath.Base(mdStudioRes.Root), "studio-readme") {
		t.Fatalf("expected derived studio-readme docs project, got ok=%v res=%+v", ok, mdStudioRes)
	}
	derivedMainMD, err := os.ReadFile(filepath.Join(mdStudioRes.Root, "project", "pages", "main.md"))
	if err != nil || !strings.Contains(string(derivedMainMD), "Single markdown file v2") || !strings.Contains(string(derivedMainMD), "Team A") {
		t.Fatalf("expected derived studio-readme/project/pages/main.md to preserve .md content, err=%v body=%q", err, string(derivedMainMD))
	}
	afterMDBytes, err := os.ReadFile(mdPath)
	if err != nil || string(afterMDBytes) != string(origMDBytes) {
		t.Fatalf("original .md file was mutated during Studio promotion")
	}
	mdRevsAfter, err := e.s.artifactSvc.Versions(mdDoc.meta.ID)
	if err != nil || len(mdRevsAfter) != 2 || mdRevsAfter[0].ID != mdRevsBefore[0].ID {
		t.Fatalf("native .md Artifacts v2 revision chain mutated: before=%v after=%v", mdRevsBefore, mdRevsAfter)
	}

	// Promote single `.docx` file -> separate `studio-agreement` `docs` folder while original `.docx` & revision chain stay intact!
	docxPath := filepath.Join(wsDir, "agreement.docx")
	origDOCXBytes, err := os.ReadFile(docxPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.artifacts().Open(OpenArtifactIntent{Path: docxPath, Origin: "files"}); err != nil {
		t.Fatal(err)
	}
	docxDoc := e.s.artifacts().board.doc
	docxRevsBefore, err := e.s.artifactSvc.Versions(docxDoc.meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.promoteSingleArtifactToStudio(docxDoc); err != nil {
		t.Fatalf("promoteSingleArtifactToStudio(.docx): %v", err)
	}
	e.s.runQueued()
	settle(tester)

	docxStudioRes, _, ok := e.s.activeStudioArtifactForWorkbench()
	if !ok || docxStudioRes.Type != oabridge.TypeDocs || !strings.HasPrefix(filepath.Base(docxStudioRes.Root), "studio-agreement") {
		t.Fatalf("expected derived studio-agreement docs project, got ok=%v res=%+v", ok, docxStudioRes)
	}
	docStateRaw, err := e.s.ArtifactStudioServer().AgentDocRead(docxStudioRes.Root)
	if err != nil {
		t.Fatalf("AgentDocRead on derived docx project: %v", err)
	}
	docStateBytes, _ := json.Marshal(docStateRaw)
	if !strings.Contains(string(docStateBytes), "Contract Draft") || !strings.Contains(string(docStateBytes), "Clause 1.") {
		t.Fatalf("expected derived Studio Docs from .docx to contain heading & paragraph, got %s", string(docStateBytes))
	}
	afterDOCXBytes, err := os.ReadFile(docxPath)
	if err != nil || !bytes.Equal(afterDOCXBytes, origDOCXBytes) {
		t.Fatal("original .docx file bytes were modified during Studio promotion")
	}
	docxRevsAfter, err := e.s.artifactSvc.Versions(docxDoc.meta.ID)
	if err != nil || len(docxRevsAfter) != len(docxRevsBefore) || docxRevsAfter[0].ID != docxRevsBefore[0].ID {
		t.Fatalf("native .docx Artifacts v2 revision chain mutated: before=%v after=%v", docxRevsBefore, docxRevsAfter)
	}

	_ = artifact.DeliveryFile
}

func TestArtifactDualLayer_StudioDocsMCPEndToEnd(t *testing.T) {
	e, wsDir, _, studioCS := setupDualLayerWorkbenchTestEnv(t)

	if got := studioTypeShortBadge(oabridge.TypeDocs); got != "文档" {
		t.Fatalf("studioTypeShortBadge(TypeDocs) = %q, want %q", got, "文档")
	}

	callStudioJSON := func(args map[string]any) map[string]any {
		t.Helper()
		raw, bad := callMCPToolRaw(t, studioCS, "artifact_studio", args)
		if bad {
			t.Fatalf("artifact_studio(%v) returned error: %s", args["action"], raw)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("unmarshal artifact_studio(%v) output %q: %v", args["action"], raw, err)
		}
		return out
	}

	// 1. `create` a `docs` Studio project
	created := callStudioJSON(map[string]any{
		"action": "create",
		"type":   "docs",
		"title":  "双层产物架构技术规范",
		"folder": "dual-layer-spec-doc",
	})
	docsRoot, _ := created["root"].(string)
	if docsRoot == "" || created["type"] != oabridge.TypeDocs {
		t.Fatalf("unexpected docs create output: %v", created)
	}
	e.s.runQueued()
	if activeRes, _, ok := e.s.activeStudioArtifactForWorkbench(); !ok || activeRes.Root != docsRoot || activeRes.Type != oabridge.TypeDocs {
		t.Fatalf("expected Workbench to focus created docs artifact, got ok=%v res=%+v", ok, activeRes)
	}

	// 2. `doc_write` primary tab + second appendix tab
	mainMD := "# 双层产物架构\n\n本体内置 **Artifacts v2** 负责单文件快速审阅。\n\n| 层级 | 定位 |\n| --- | --- |\n| 第一层 | 原生单文件预览 |\n| 第二层 | 工坊多人共创 |\n"
	callStudioJSON(map[string]any{
		"action":    "doc_write",
		"root":      docsRoot,
		"tab_id":    "main",
		"tab_title": "架构总览",
		"content":   mainMD,
	})
	callStudioJSON(map[string]any{
		"action":    "doc_write",
		"root":      docsRoot,
		"tab_id":    "rollout",
		"tab_title": "上线核查",
		"content":   "## 验收标准\n\n- 禁用扩展零白屏\n- 单向派生不改原文件\n",
	})

	// 3. `doc_read` verifies multi-tab state & outline
	readOut := callStudioJSON(map[string]any{
		"action": "doc_read",
		"root":   docsRoot,
	})
	tabs, _ := readOut["tabs"].([]any)
	if len(tabs) != 2 {
		t.Fatalf("expected 2 tabs from doc_read, got %d (%v)", len(tabs), readOut)
	}

	// 4. `doc_suggest` adds a Track-Changes suggestion card
	sugOut := callStudioJSON(map[string]any{
		"action":      "doc_suggest",
		"root":        docsRoot,
		"tab_id":      "main",
		"anchor":      "本体内置 **Artifacts v2** 负责单文件快速审阅。",
		"original":    "单文件快速审阅",
		"replacement": "120Hz 原生单文件阅读与批量批注审阅",
		"rationale":   "明确帧率指标与批量批注能力",
	})
	sugMap, _ := sugOut["suggestion"].(map[string]any)
	if sugMap["id"] == "" || sugMap["status"] != "open" {
		t.Fatalf("expected open Track-Changes suggestion, got %v", sugOut)
	}

	// 5. `doc_export` to `.docx` (and `.md`)
	exportPath := filepath.Join(wsDir, "dual-layer-spec.docx")
	expOut := callStudioJSON(map[string]any{
		"action": "doc_export",
		"root":   docsRoot,
		"format": "docx",
		"file":   "dual-layer-spec.docx",
	})
	if gotFile, _ := expOut["file"].(string); gotFile != exportPath {
		t.Fatalf("expected exported file %q, got %q", exportPath, gotFile)
	}
	docxRaw, err := os.ReadFile(exportPath)
	if err != nil || len(docxRaw) < 1024 {
		t.Fatalf("expected valid exported .docx (>1KB), err=%v size=%d", err, len(docxRaw))
	}
	zr, err := zip.NewReader(bytes.NewReader(docxRaw), int64(len(docxRaw)))
	if err != nil {
		t.Fatalf("exported .docx is not a valid ZIP archive: %v", err)
	}
	var docXML string
	for _, zf := range zr.File {
		if zf.Name == "word/document.xml" {
			rc, oerr := zf.Open()
			if oerr != nil {
				t.Fatal(oerr)
			}
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			docXML = string(b)
		}
	}
	if !strings.Contains(docXML, "双层产物架构") || !strings.Contains(docXML, "上线核查") {
		t.Fatalf("exported word/document.xml missing expected multi-tab text: %q", docXML)
	}

	// 6. `check` validates 0 problems
	chkOut := callStudioJSON(map[string]any{
		"action": "check",
		"root":   docsRoot,
	})
	chkMap, _ := chkOut["check"].(map[string]any)
	if probs, _ := chkMap["problems"].(float64); probs != 0 {
		t.Fatalf("expected 0 check problems on valid Studio Docs project, got %v", chkOut)
	}
}
