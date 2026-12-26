package oabridge

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentlite/internal/modules/oabridge/docscore"
)

func assertValidXLSXArchive(t *testing.T, xlsxPath string) []byte {
	t.Helper()
	raw, err := os.ReadFile(xlsxPath)
	if err != nil {
		t.Fatalf("read %s: %v", xlsxPath, err)
	}
	if len(raw) < 512 {
		t.Fatalf("expected non-trivial xlsx archive at %s, got %d bytes", xlsxPath, len(raw))
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open xlsx zip %s: %v", xlsxPath, err)
	}
	hasWorkbookXML := false
	for _, f := range zr.File {
		if f.Name == "xl/workbook.xml" {
			hasWorkbookXML = true
			break
		}
	}
	if !hasWorkbookXML {
		t.Fatalf("xlsx %s missing xl/workbook.xml", xlsxPath)
	}
	return raw
}

func assertValidDOCXArchive(t *testing.T, raw []byte) {
	t.Helper()
	if len(raw) < 1024 {
		t.Fatalf("expected valid .docx > 1KB, got %d bytes", len(raw))
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open docx zip: %v", err)
	}
	hasDocXML := false
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			hasDocXML = true
			break
		}
	}
	if !hasDocXML {
		t.Fatalf("docx archive missing word/document.xml")
	}
}

func TestDeriskSheetsAutoMirrorWorkbookXLSX(t *testing.T) {
	tmp := t.TempDir()
	srv := NewServer(nil, filepath.Join(tmp, "downloads"), nil)
	defer srv.Close()

	sheetsRoot := filepath.Join(tmp, "budget-sheet")
	if _, err := srv.Open(OpenRequest{
		Root:   sheetsRoot,
		Type:   TypeSheets,
		Title:  "Q4 Budget",
		Create: true,
	}); err != nil {
		t.Fatalf("Open(sheets): %v", err)
	}

	// 1. Apply edits via AgentSheetUpdate WITHOUT calling AgentSheetExport -> workbook.xlsx must appear automatically.
	if _, err := srv.AgentSheetUpdate(sheetsRoot, map[string]any{
		"kind": "applyEdits",
		"base": 0,
		"edits": []any{
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Sheet1",
				"topLeft": "A1",
				"rows": []any{
					[]any{"Item", "Q1", "Q2", "Total"},
					[]any{"Compute", 1200, 1800, "=B2+C2"},
				},
			},
		},
	}); err != nil {
		t.Fatalf("AgentSheetUpdate: %v", err)
	}

	mirrorPath := filepath.Join(sheetsRoot, "workbook.xlsx")
	firstBytes := assertValidXLSXArchive(t, mirrorPath)

	// 2. Apply a web editor PageSend mutation -> workbook.xlsx must update automatically on disk.
	art, ok := srv.GetByRoot(sheetsRoot)
	if !ok || art.Sheet == nil {
		t.Fatalf("expected open SheetHost")
	}
	rev := art.Sheet.Revision()
	sendAns := art.Sheet.PageSend(map[string]any{
		"base": rev,
		"edits": []any{
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Sheet1",
				"topLeft": "A3",
				"rows": []any{
					[]any{"Storage", 450, 550, "=B3+C3"},
				},
			},
		},
	}, SheetViewer{ID: "owner", Name: "Owner", CanEdit: true, IsOwner: true})
	if sendAns["kind"] != "saved" {
		t.Fatalf("PageSend expected saved, got %+v", sendAns)
	}
	secondBytes := assertValidXLSXArchive(t, mirrorPath)
	if bytes.Equal(firstBytes, secondBytes) {
		t.Fatalf("expected workbook.xlsx to refresh after PageSend")
	}

	// 3. Remove workbook.xlsx and reopen existing folder with sheet/edits.jsonl -> workbook.xlsx must be regenerated on open.
	_ = srv.Close()
	if err := os.Remove(mirrorPath); err != nil {
		t.Fatalf("remove mirror workbook.xlsx: %v", err)
	}
	srv2 := NewServer(nil, filepath.Join(tmp, "downloads"), nil)
	defer srv2.Close()
	if _, err := srv2.Open(OpenRequest{Root: sheetsRoot}); err != nil {
		t.Fatalf("reopen sheets folder: %v", err)
	}
	assertValidXLSXArchive(t, mirrorPath)
}

func TestDeriskBuildArtifactStudioVerifyScript(t *testing.T) {
	scriptPath, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "scripts", "build-artifact-studio.sh"))
	if err != nil {
		t.Fatalf("resolve script path: %v", err)
	}
	cmd := exec.Command(scriptPath, "--verify")
	env := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "OPEN_ARTIFACT_UPSTREAM=") {
			env = append(env, kv)
		}
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build-artifact-studio.sh --verify failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "OK: verified") {
		t.Fatalf("unexpected verify output: %s", string(out))
	}
}

func TestDeriskThemeBridgeChineseChromePatchAndPlainMarkdownIsolation(t *testing.T) {
	injected := InjectEditorHTML("<!doctype html><html lang=\"zh-CN\"><head></head><body><div>已保存</div></body></html>", "softdark", true)
	for _, want := range []string{
		`id="__agentlite_theme_bridge__"`,
		`window.__AGENTLITE_SET_SKIN__`,
		`id="__agentlite_studio_theme__"`,
		`html:root[data-theme][data-al-skin="paper"]`,
		`html:root[data-theme][data-al-skin="softdark"]`,
		`html:root[data-theme][data-al-skin="dark"]`,
		`html:root[data-theme][data-al-skin="glass"]`,
		`id="__agentlite_collab_boot__"`,
		`/_lan/collab-overlay.js`,
		`<link rel="stylesheet" href="/_lan/lo-comments.css">`,
		`<script src="/_lan/lo-comments.js"></script>`,
		`id="__agentlite_studio_chrome__"`,
		`id="__agentlite_studio_identity__"`,
		`crypto.randomUUID`,
	} {
		if !strings.Contains(injected, want) {
			t.Fatalf("InjectEditorHTML missing expected 4-skin/collab bridge token %q", want)
		}
	}
	if strings.Index(injected, "/_lan/lo-comments.js") > strings.Index(injected, "</head>") {
		t.Fatalf("shared comment rail must be injected inside <head>")
	}
	if strings.Contains(injected, "__AL_CHROME_I18N_OBS__") {
		t.Fatalf("InjectEditorHTML must not contain obsolete upstream-English MutationObserver dictionary hack")
	}

	// All 8 Studio types must resolve a self-owned Chinese editor HTML directly (zero assets.zip).
	for _, typ := range []string{TypeDocs, TypeDesign, TypeDesignSystem, TypeSlides, TypeSheets, TypeWhiteboard, TypeCanvas, TypeVerify} {
		html, ok := EditorHTMLForType(typ)
		if !ok || len(html) < 4096 || !strings.Contains(strings.ToLower(html), "<html") {
			t.Fatalf("EditorHTMLForType(%q) invalid: ok=%v len=%d", typ, ok, len(html))
		}
	}

	// Plain folder containing README.md and markdown subdirectories (no project/doc.json) MUST NOT match DetectType!
	wsDir := t.TempDir()
	plainDir := filepath.Join(wsDir, "plain-repo")
	if err := os.MkdirAll(filepath.Join(plainDir, "project"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plainDir, "README.md"), []byte("# Plain Repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plainDir, "project", "notes.md"), []byte("# Notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := DetectType(plainDir); got != "" {
		t.Fatalf("plain Markdown folder without project/doc.json must have DetectType == \"\", got %q", got)
	}
	if found := ScanWorkspaceArtifacts(wsDir); len(found) != 0 {
		t.Fatalf("ScanWorkspaceArtifacts must ignore plain Markdown folders lacking project/doc.json, got %+v", found)
	}
}

func TestDeriskStudioDocsEndToEndSkinAndLANCollab(t *testing.T) {
	tmp := t.TempDir()
	srv := NewServer(nil, filepath.Join(tmp, "downloads"), nil)
	defer srv.Close()
	srv.SetHostSkin("softdark")

	docsRoot := filepath.Join(tmp, "ws", "prd-cloud-doc")
	openRes, err := srv.Open(OpenRequest{
		Root:      docsRoot,
		Type:      TypeDocs,
		Title:     "双层产物架构方案",
		SessionID: "sess-docs",
		Create:    true,
	})
	if err != nil {
		t.Fatalf("Open(docs): %v", err)
	}
	if DetectType(docsRoot) != TypeDocs {
		t.Fatalf("DetectType(docs) = %q, want %q", DetectType(docsRoot), TypeDocs)
	}
	if StudioTypeTitle(TypeDocs) != "协作云文档 (Docs)" {
		t.Fatalf("StudioTypeTitle(TypeDocs) = %q", StudioTypeTitle(TypeDocs))
	}
	if ReadIndexTitle(docsRoot, TypeDocs) != "双层产物架构方案" {
		t.Fatalf("ReadIndexTitle(docs) = %q", ReadIndexTitle(docsRoot, TypeDocs))
	}

	// 1. Write 2 Markdown tabs via AgentDocWrite.
	mainMD := "# 双层产物架构方案\n\n## 核心目标\n\n| 层级 | 定位 |\n| --- | --- |\n| 基础层 | 单文件极速预览 |\n| 扩展层 | 多人协同工坊 |\n"
	if _, err := srv.AgentDocWrite(docsRoot, "main", "总体架构", mainMD); err != nil {
		t.Fatalf("AgentDocWrite(main): %v", err)
	}
	milestoneMD := "# 里程碑计划\n\n- [x] 纯 Go OOXML 导出\n- [ ] 局域网多人联调\n"
	if _, err := srv.AgentDocWrite(docsRoot, "milestones", "里程碑", milestoneMD); err != nil {
		t.Fatalf("AgentDocWrite(milestones): %v", err)
	}

	// 2. Propose Track-Changes suggestion via AgentDocSuggest.
	sugRaw, err := srv.AgentDocSuggest(
		docsRoot,
		"main",
		"单文件极速预览",
		"| 基础层 | 单文件极速预览 |",
		"| 基础层 | 120Hz 原生侧栏预览与 PR 批注 |",
		"明确 120Hz 侧栏性能指标与 PR 批量评审能力。",
	)
	if err != nil {
		t.Fatalf("AgentDocSuggest: %v", err)
	}
	sug, ok := sugRaw.(docscore.Suggestion)
	if !ok || sug.ID == "" || sug.Status != docscore.SuggestionOpen {
		t.Fatalf("unexpected AgentDocSuggest return: %#v", sugRaw)
	}

	// 3. Read full state via AgentDocRead.
	stateRaw, err := srv.AgentDocRead(docsRoot)
	if err != nil {
		t.Fatalf("AgentDocRead: %v", err)
	}
	state, ok := stateRaw.(docscore.DocState)
	if !ok || len(state.Tabs) != 2 || state.OpenCount != 1 {
		t.Fatalf("unexpected DocState: %+v", stateRaw)
	}

	// 4. Export Word (.docx) & Markdown (.md) via AgentDocExport.
	docxPath, err := srv.AgentDocExport(docsRoot, "docx", "", "")
	if err != nil {
		t.Fatalf("AgentDocExport(docx): %v", err)
	}
	docxBytes, err := os.ReadFile(docxPath)
	if err != nil {
		t.Fatalf("read exported docx: %v", err)
	}
	assertValidDOCXArchive(t, docxBytes)

	mdOutPath, err := srv.AgentDocExport(docsRoot, "md", "main", "")
	if err != nil {
		t.Fatalf("AgentDocExport(md): %v", err)
	}
	if mdBytes, err := os.ReadFile(mdOutPath); err != nil || !strings.Contains(string(mdBytes), "双层产物架构方案") {
		t.Fatalf("unexpected exported md: err=%v", err)
	}

	// 5. Check(docsRoot) must pass with 0 problems.
	chk, err := srv.Check(docsRoot)
	if err != nil || chk.Problems != 0 {
		t.Fatalf("Check(docs) expected 0 problems, got err=%v res=%+v", err, chk)
	}

	// 6. Verify editor HTML serves docscore.EditorHTML() with 4-skin CSS + collab overlay script!
	lbHandler := srv.LoopbackHandler(8799)
	pageURL := "http://127.0.0.1:8799/docs/" + openRes.Token + "/"
	req := httptest.NewRequest(http.MethodGet, pageURL, nil)
	req.Host = "127.0.0.1:8799"
	rec := httptest.NewRecorder()
	lbHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /docs/<token>/ status = %d: %s", rec.Code, rec.Body.String())
	}
	html := rec.Body.String()
	for _, want := range []string{
		`id="__agentlite_theme_bridge__"`,
		`id="__agentlite_studio_theme__"`,
		`id="__agentlite_collab_boot__"`,
		`/_lan/collab-overlay.js`,
		`html:root[data-theme][data-al-skin="softdark"]`,
		`修订建议`,
		`目录大纲`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("Studio Docs HTML missing %q", want)
		}
	}

	// 7. Verify LAN commenter role permissions:
	// - CAN export .docx (_api/doc/export)
	// - CAN propose Track-Changes suggestion (_api/doc/suggest)
	// - CANNOT directly overwrite tabs (_api/doc/write -> 403)
	shareInfo, err := srv.SetLANShare(docsRoot, true, RoleCommenter, false)
	if err != nil {
		t.Fatalf("SetLANShare(docs): %v", err)
	}
	lanHandler := srv.LANHandler(9799)
	lanBase := "http://192.168.1.20:9799/docs/" + openRes.Token + "/"

	expReq := httptest.NewRequest(http.MethodGet, lanBase+"_api/doc/export?format=docx", nil)
	expReq.Host = "192.168.1.20:9799"
	expReq.Header.Set("X-AgentLite-Share-Token", shareInfo.Token)
	expRec := httptest.NewRecorder()
	lanHandler.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK {
		t.Fatalf("LAN commenter _api/doc/export status = %d: %s", expRec.Code, expRec.Body.String())
	}
	assertValidDOCXArchive(t, expRec.Body.Bytes())

	sugBody, _ := json.Marshal(map[string]any{
		"tabId":       "milestones",
		"original":    "- [ ] 局域网多人联调",
		"replacement": "- [x] 局域网多人联调（已验证彩标与修订卡片）",
		"rationale":   "实测通过后更新勾选状态。",
	})
	lanSugReq := httptest.NewRequest(http.MethodPost, lanBase+"_api/doc/suggest", bytes.NewReader(sugBody))
	lanSugReq.Host = "192.168.1.20:9799"
	lanSugReq.Header.Set("X-AgentLite-Share-Token", shareInfo.Token)
	lanSugReq.Header.Set("X-AgentLite-Actor-Kind", "agent")
	lanSugReq.Header.Set("X-AgentLite-Actor-Name", "产品-阿泽")
	lanSugRec := httptest.NewRecorder()
	lanHandler.ServeHTTP(lanSugRec, lanSugReq)
	if lanSugRec.Code != http.StatusOK {
		t.Fatalf("LAN commenter _api/doc/suggest expected 200, got %d: %s", lanSugRec.Code, lanSugRec.Body.String())
	}

	writeBody, _ := json.Marshal(map[string]any{
		"tabId":    "main",
		"markdown": "# Overwrite attempt",
	})
	lanWriteReq := httptest.NewRequest(http.MethodPost, lanBase+"_api/doc/write", bytes.NewReader(writeBody))
	lanWriteReq.Host = "192.168.1.20:9799"
	lanWriteReq.Header.Set("X-AgentLite-Share-Token", shareInfo.Token)
	lanWriteRec := httptest.NewRecorder()
	lanHandler.ServeHTTP(lanWriteRec, lanWriteReq)
	if lanWriteRec.Code != http.StatusForbidden {
		t.Fatalf("LAN commenter _api/doc/write expected 403, got %d", lanWriteRec.Code)
	}

	// Owner accepts the first Track-Changes suggestion via _api/doc/decide -> disk main.md updates!
	decideBody, _ := json.Marshal(map[string]any{
		"id":     sug.ID,
		"accept": true,
	})
	decideReq := httptest.NewRequest(http.MethodPost, pageURL+"_api/doc/decide", bytes.NewReader(decideBody))
	decideReq.Host = "127.0.0.1:8799"
	decideRec := httptest.NewRecorder()
	lbHandler.ServeHTTP(decideRec, decideReq)
	if decideRec.Code != http.StatusOK {
		t.Fatalf("Owner _api/doc/decide failed (%d): %s", decideRec.Code, decideRec.Body.String())
	}
	diskMain, err := os.ReadFile(filepath.Join(docsRoot, "project", "pages", "main.md"))
	if err != nil || !strings.Contains(string(diskMain), "120Hz 原生侧栏预览与 PR 批注") {
		t.Fatalf("expected accepted suggestion applied to project/pages/main.md, got:\n%s", string(diskMain))
	}

	// 8. External .md file modification on disk broadcasts live "doc" event via rescanArtifact!
	art, _ := srv.GetByRoot(docsRoot)
	docEvents := make(chan any, 4)
	detach := srv.attachEventClient(art, "test-sse-client", Viewer{ID: "owner", Name: "Owner", Role: RoleOwner}, func(ev string, payload any) {
		if ev == "doc" {
			docEvents <- payload
		}
	}, func() {})
	defer detach()

	extMD := string(diskMain) + "\n## 外部编辑器追加章节\n\n直接落盘标准 Markdown。\n"
	if err := os.WriteFile(filepath.Join(docsRoot, "project", "pages", "main.md"), []byte(extMD), 0o644); err != nil {
		t.Fatal(err)
	}
	srv.NotifyExternalChange(docsRoot)
	select {
	case evPayload := <-docEvents:
		b, _ := json.Marshal(evPayload)
		if !strings.Contains(string(b), "外部编辑器追加章节") {
			t.Fatalf("expected external .md change in broadcast doc state, got %s", string(b))
		}
	default:
		t.Fatalf("expected NotifyExternalChange to broadcast 'doc' event for external .md edit")
	}

	// Also verify LAN browser cookie join works on /s/<token> -> /docs/<token>/.
	joinReq := httptest.NewRequest(http.MethodPost, "http://192.168.1.20:9799/s/"+shareInfo.Token, strings.NewReader("name="+url.QueryEscape("产品-阿泽")))
	joinReq.Host = "192.168.1.20:9799"
	joinRec := httptest.NewRecorder()
	lanHandler.ServeHTTP(joinRec, joinReq)
	if joinRec.Code != http.StatusSeeOther || !strings.HasPrefix(joinRec.Header().Get("Location"), "/docs/"+openRes.Token+"/") {
		t.Fatalf("unexpected LAN join redirect (%d): %q", joinRec.Code, joinRec.Header().Get("Location"))
	}
}
