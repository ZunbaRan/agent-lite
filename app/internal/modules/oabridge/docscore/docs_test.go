package docscore

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScaffoldCheckAndPlainFolderIsolation(t *testing.T) {
	plainDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(plainDir, "README.md"), []byte("# 普通单文件\n"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	if IsDocsFolder(plainDir) {
		t.Fatalf("expected plain directory with only README.md NOT to be detected as docs folder")
	}

	root := t.TempDir()
	if err := Scaffold(root, "产品架构设计说明书"); err != nil {
		t.Fatalf("Scaffold failed: %v", err)
	}
	if !IsDocsFolder(root) {
		t.Fatalf("expected IsDocsFolder=true after Scaffold")
	}
	if got := ReadTitle(root); got != "产品架构设计说明书" {
		t.Fatalf("ReadTitle = %q, want %q", got, "产品架构设计说明书")
	}

	findings := Check(root)
	if len(findings) != 0 {
		t.Fatalf("expected 0 check findings on fresh scaffold, got %+v", findings)
	}

	// Remove pages/main.md and confirm Check reports an error finding
	mainPage := filepath.Join(root, "project", "pages", "main.md")
	if err := os.Remove(mainPage); err != nil {
		t.Fatalf("remove main.md: %v", err)
	}
	findings = Check(root)
	if len(findings) == 0 || findings[0].Level != "error" {
		t.Fatalf("expected error finding when pages/main.md is missing, got %+v", findings)
	}

	// Verify embedded EditorHTML is self-contained, Chinese, 4-skin CSS var ready, and offline-clean
	htmlStr := EditorHTML()
	for _, mustContain := range []string{
		"协作云文档",
		"文档页签",
		"目录大纲",
		"字数统计",
		"富文本写作",
		"Markdown 源码",
		"sel-comment-btn",
		"@Agent",
		"修订建议",
		"LoComments.mountStudio",
		"lo-rail-mount",
		"--surface-subtle",
		"data-collab-anchor",
		"_api/events",
	} {
		if !strings.Contains(htmlStr, mustContain) {
			t.Errorf("EditorHTML missing required token %q", mustContain)
		}
	}
	if strings.Contains(htmlStr, "让 Agent 润色/改写") {
		t.Errorf("EditorHTML must keep only the selection comment entry without a standalone 让 Agent 润色/改写 button")
	}
	if strings.Contains(htmlStr, "批注") {
		t.Errorf("EditorHTML must call comments 评论 everywhere; 批注 is reserved for native Office annotations")
	}
	if strings.Contains(htmlStr, "https://cdn.") || strings.Contains(htmlStr, "https://unpkg.") || strings.Contains(htmlStr, "https://jsdelivr") {
		t.Errorf("EditorHTML must not contain external CDN dependencies")
	}
}

func TestMultiTabWriteExternalPickupAndPathJail(t *testing.T) {
	root := t.TempDir()
	if err := Scaffold(root, "多页签云文档"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}

	var events []string
	host, err := NewHost(root, func(ev string, _ any) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	// Reject path traversal attempts
	if _, err := host.WriteTab("../escape", "非法", "bad", "tester"); err == nil {
		t.Fatalf("expected path traversal tabID to be rejected")
	}
	if _, err := host.WriteTab("sub/escape", "非法", "bad", "tester"); err == nil {
		t.Fatalf("expected slash in tabID to be rejected")
	}

	// Cannot delete the last remaining tab
	if _, err := host.DeleteTab("main"); err == nil {
		t.Fatalf("expected deleting sole tab to fail")
	}

	// Write rich content to main tab and add a second tab
	mainMD := "# 总体目标\n\n实现纯内网零依赖协同写作。\n\n```bash\n# 代码块里的注释不应进入大纲\ngo test ./...\n```\n\n## 核心指标\n\n支持 **120Hz** 预览与局域网彩标。\n"
	if _, err := host.WriteTab("main", "总体方案", mainMD, "owner"); err != nil {
		t.Fatalf("WriteTab main: %v", err)
	}
	state, err := host.WriteTab("api-spec", "接口规范", "# 接口设计\n\n### 状态读取接口\n\n返回完整 JSON 状态。\n", "owner")
	if err != nil {
		t.Fatalf("WriteTab api-spec: %v", err)
	}
	if len(state.Tabs) != 2 {
		t.Fatalf("len(Tabs) = %d, want 2", len(state.Tabs))
	}
	if len(state.Tabs[0].Outline) != 2 {
		t.Fatalf("main tab outline = %+v, want 2 headings (code block comment excluded)", state.Tabs[0].Outline)
	}
	if state.Stats.Words < 20 {
		t.Fatalf("expected mixed Chinese/English word count >= 20, got %+v", state.Stats)
	}

	// Simulate external Agent write_file tool directly editing project/pages/api-spec.md on disk
	extPath := filepath.Join(root, "project", "pages", "api-spec.md")
	extMD := "# 接口设计\n\n## 新增导出接口\n\n由外部 Agent 工具直接写入磁盘的标准 Markdown。\n"
	if err := os.WriteFile(extPath, []byte(extMD), 0o644); err != nil {
		t.Fatalf("external os.WriteFile: %v", err)
	}

	liveState, err := host.ReadState()
	if err != nil {
		t.Fatalf("ReadState after external edit: %v", err)
	}
	if !strings.Contains(liveState.Tabs[1].Markdown, "由外部 Agent 工具直接写入磁盘") {
		t.Fatalf("ReadState did not pick up external .md edit immediately: %q", liveState.Tabs[1].Markdown)
	}
	if len(liveState.Tabs[1].Outline) != 2 || liveState.Tabs[1].Outline[1].Text != "新增导出接口" {
		t.Fatalf("unexpected live outline after external edit: %+v", liveState.Tabs[1].Outline)
	}

	// Delete second tab
	afterDel, err := host.DeleteTab("api-spec")
	if err != nil {
		t.Fatalf("DeleteTab api-spec: %v", err)
	}
	if len(afterDel.Tabs) != 1 || afterDel.Tabs[0].ID != "main" {
		t.Fatalf("unexpected tabs after DeleteTab: %+v", afterDel.Tabs)
	}
	if len(events) < 3 {
		t.Fatalf("expected broadcast events to fire, got %v", events)
	}
}

func TestTrackChangesProposeAndDecide(t *testing.T) {
	root := t.TempDir()
	if err := Scaffold(root, "修订评审测试"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	host, err := NewHost(root, nil)
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	initial := "# 部署方案\n\n当前系统依赖 Node.js 运行时编译。\n"
	if _, err := host.WriteTab("main", "正文", initial, "owner"); err != nil {
		t.Fatalf("WriteTab: %v", err)
	}

	// 1. Propose replacement suggestion and accept it
	sug1, err := host.ProposeSuggestion(SuggestionInput{
		TabID:       "main",
		AnchorQuote: "依赖 Node.js 运行时编译",
		Original:    "当前系统依赖 Node.js 运行时编译。",
		Replacement: "当前系统采用 100% 纯 Go 原生单二进制部署，零外部运行时依赖。",
		Rationale:   "消除内网环境外部二进制依赖",
		Author:      "✦ Agent Lite",
	})
	if err != nil {
		t.Fatalf("ProposeSuggestion 1: %v", err)
	}
	if sug1.Status != SuggestionOpen {
		t.Fatalf("sug1.Status = %q, want open", sug1.Status)
	}

	state, err := host.DecideSuggestion(sug1.ID, true, "产品-阿泽")
	if err != nil {
		t.Fatalf("DecideSuggestion accept: %v", err)
	}
	if state.OpenCount != 0 {
		t.Fatalf("OpenCount = %d, want 0", state.OpenCount)
	}
	if !strings.Contains(state.Tabs[0].Markdown, "100% 纯 Go 原生单二进制部署") {
		t.Fatalf("accepted suggestion not applied to markdown: %q", state.Tabs[0].Markdown)
	}
	diskBytes, err := os.ReadFile(filepath.Join(root, "project", "pages", "main.md"))
	if err != nil || !strings.Contains(string(diskBytes), "100% 纯 Go 原生单二进制部署") {
		t.Fatalf("accepted suggestion not persisted to disk main.md: %q", string(diskBytes))
	}

	// 2. Propose append suggestion (Original == "") and accept it
	sugAppend, err := host.ProposeSuggestion(SuggestionInput{
		TabID:       "main",
		Original:    "",
		Replacement: "## 安全审计结论\n\n已通过离线沙箱验收。",
		Rationale:   "补充安全章节",
	})
	if err != nil {
		t.Fatalf("ProposeSuggestion append: %v", err)
	}
	state, err = host.DecideSuggestion(sugAppend.ID, true, "owner")
	if err != nil {
		t.Fatalf("DecideSuggestion accept append: %v", err)
	}
	if !strings.Contains(state.Tabs[0].Markdown, "## 安全审计结论") {
		t.Fatalf("append suggestion not applied: %q", state.Tabs[0].Markdown)
	}

	// 3. Propose another suggestion and reject it
	sugReject, err := host.ProposeSuggestion(SuggestionInput{
		TabID:       "main",
		Original:    "已通过离线沙箱验收。",
		Replacement: "暂未通过验收。",
		Rationale:   "测试拒绝分支",
	})
	if err != nil {
		t.Fatalf("ProposeSuggestion reject: %v", err)
	}
	state, err = host.DecideSuggestion(sugReject.ID, false, "owner")
	if err != nil {
		t.Fatalf("DecideSuggestion reject: %v", err)
	}
	if !strings.Contains(state.Tabs[0].Markdown, "已通过离线沙箱验收。") || strings.Contains(state.Tabs[0].Markdown, "暂未通过验收。") {
		t.Fatalf("rejected suggestion must not mutate markdown: %q", state.Tabs[0].Markdown)
	}
}

func TestDOCXExportAndImportRoundTrip(t *testing.T) {
	srcRoot := t.TempDir()
	if err := Scaffold(srcRoot, "季度技术规划"); err != nil {
		t.Fatalf("Scaffold src: %v", err)
	}
	srcHost, err := NewHost(srcRoot, nil)
	if err != nil {
		t.Fatalf("NewHost src: %v", err)
	}

	richMD := strings.Join([]string{
		"# 一级总标题",
		"",
		"这是一段包含 **重点加粗**、*斜体强调* 以及 `CGO_ENABLED=0` 行内代码与 [内网规范](https://intranet.local/spec) 的正文段落。",
		"",
		"## 二级列表与清单",
		"",
		"- 无序条目甲",
		"- 无序条目乙",
		"",
		"1. 第一阶段里程碑",
		"2. 第二阶段里程碑",
		"",
		"- [x] 已完成核心引擎",
		"- [ ] 待完成压测报告",
		"",
		"### 三级引用与代码",
		"",
		"> 引用块：保持单文件架构与工坊工程目录严格物理隔离。",
		"",
		"```go",
		"func main() {",
		"    println(\"pure-go\")",
		"}",
		"```",
		"",
		"---",
		"",
		"#### 四级对照表",
		"",
		"| 模块名称 | 交付状态 | 负责人 |",
		"| --- | --- | --- |",
		"| 云文档内核 | 已完成 | 张三 |",
		"| 局域网彩标 | 联调中 | 李四 |",
		"",
	}, "\n")

	if _, err := srcHost.WriteTab("main", "核心方案", richMD, "owner"); err != nil {
		t.Fatalf("WriteTab main: %v", err)
	}
	if _, err := srcHost.WriteTab("appendix", "附录说明", "## 附录 A\n\n补充跨页签合并导出验证。\n", "owner"); err != nil {
		t.Fatalf("WriteTab appendix: %v", err)
	}

	// Test multi-tab DOCX export (tabID == "")
	allName, allDocx, err := srcHost.ExportDOCX("")
	if err != nil {
		t.Fatalf("ExportDOCX all: %v", err)
	}
	if !strings.HasSuffix(allName, ".docx") || len(allDocx) < 1500 {
		t.Fatalf("unexpected allDocx %q (%d bytes)", allName, len(allDocx))
	}
	verifyValidOOXMLArchive(t, allDocx)

	// Test single-tab DOCX export & round-trip import into a destination Host
	fileName, singleDocx, err := srcHost.ExportDOCX("main")
	if err != nil {
		t.Fatalf("ExportDOCX main: %v", err)
	}
	if !strings.HasSuffix(fileName, ".docx") {
		t.Fatalf("unexpected export file name %q", fileName)
	}
	verifyValidOOXMLArchive(t, singleDocx)

	dstRoot := t.TempDir()
	if err := Scaffold(dstRoot, "导入验证文档"); err != nil {
		t.Fatalf("Scaffold dst: %v", err)
	}
	dstHost, err := NewHost(dstRoot, nil)
	if err != nil {
		t.Fatalf("NewHost dst: %v", err)
	}

	importedTabID, dstState, err := dstHost.ImportDOCX("核心方案.docx", singleDocx)
	if err != nil {
		t.Fatalf("ImportDOCX: %v", err)
	}
	if importedTabID == "" {
		t.Fatalf("expected non-empty importedTabID")
	}

	var importedMD string
	for _, tab := range dstState.Tabs {
		if tab.ID == importedTabID {
			importedMD = tab.Markdown
			break
		}
	}
	for _, expectedFragment := range []string{
		"# 一级总标题",
		"**重点加粗**",
		"*斜体强调*",
		"`CGO_ENABLED=0`",
		"[内网规范](https://intranet.local/spec)",
		"## 二级列表与清单",
		"- 无序条目甲",
		"1. 第一阶段里程碑",
		"- [x] 已完成核心引擎",
		"- [ ] 待完成压测报告",
		"### 三级引用与代码",
		"> 引用块：保持单文件架构与工坊工程目录严格物理隔离。",
		"println(\"pure-go\")",
		"#### 四级对照表",
		"| 模块名称 | 交付状态 | 负责人 |",
		"| 云文档内核 | 已完成 | 张三 |",
	} {
		if !strings.Contains(importedMD, expectedFragment) {
			t.Errorf("round-trip imported Markdown missing %q\nFull imported MD:\n%s", expectedFragment, importedMD)
		}
	}
}

func verifyValidOOXMLArchive(t *testing.T, raw []byte) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("zip.NewReader failed: %v", err)
	}
	required := map[string]bool{
		"[Content_Types].xml":          false,
		"_rels/.rels":                  false,
		"word/_rels/document.xml.rels": false,
		"word/styles.xml":              false,
		"word/document.xml":            false,
	}
	for _, f := range zr.File {
		if _, ok := required[f.Name]; ok {
			required[f.Name] = true
		}
		if strings.HasSuffix(f.Name, ".xml") || strings.HasSuffix(f.Name, ".rels") {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open zip entry %s: %v", f.Name, err)
			}
			data, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatalf("read zip entry %s: %v", f.Name, err)
			}
			// Verify strict XML well-formedness
			dec := xml.NewDecoder(bytes.NewReader(data))
			for {
				_, xerr := dec.Token()
				if xerr == io.EOF {
					break
				}
				if xerr != nil {
					t.Fatalf("malformed XML in %s: %v\n%s", f.Name, xerr, string(data))
				}
			}
			if f.Name == "word/document.xml" && !strings.Contains(string(data), "<w:tbl>") {
				t.Errorf("expected word/document.xml to contain <w:tbl> table markup")
			}
		}
	}
	for name, seen := range required {
		if !seen {
			t.Errorf("missing required OOXML part %q in .docx archive", name)
		}
	}
}

func TestServeAPIEndpointsAndReadOnlyGuard(t *testing.T) {
	root := t.TempDir()
	if err := Scaffold(root, "API 路由测试"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	host, err := NewHost(root, nil)
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	callAPI := func(method, route, body string, canEdit bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1/"+route, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		routePath := route
		if qIdx := strings.IndexByte(routePath, '?'); qIdx >= 0 {
			routePath = routePath[:qIdx]
		}
		handled, _, serr := host.ServeAPI(routePath, rec, req, "viewer-1", "测试员", canEdit)
		if serr != nil {
			t.Fatalf("ServeAPI(%s) returned unexpected err: %v", route, serr)
		}
		if !handled {
			t.Fatalf("ServeAPI(%s) returned handled=false", route)
		}
		return rec
	}

	// 1. Read-only guard (canEdit = false) must block all mutating routes with 403
	for _, mut := range []struct {
		route string
		body  string
	}{
		{"_api/doc/write", `{"tabId":"main","markdown":"# 篡改"}`},
		{"_api/doc/title", `{"title":"篡改标题"}`},
		{"_api/doc/tab/delete", `{"tabId":"main"}`},
		{"_api/doc/suggest", `{"tabId":"main","original":"a","replacement":"b"}`},
		{"_api/doc/decide", `{"id":"sug_1","accept":true}`},
		{"_api/doc/import?name=hack.md", `# hack`},
	} {
		rec := callAPI(http.MethodPost, mut.route, mut.body, false)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on %s when canEdit=false, got %d (%s)", mut.route, rec.Code, rec.Body.String())
		}
	}

	// Read-only state and export must still succeed when canEdit = false
	recState := callAPI(http.MethodGet, "_api/doc/state", "", false)
	if recState.Code != http.StatusOK {
		t.Fatalf("GET _api/doc/state with canEdit=false returned %d", recState.Code)
	}
	recExp := callAPI(http.MethodGet, "_api/doc/export?format=docx", "", false)
	if recExp.Code != http.StatusOK || recExp.Body.Len() < 1000 {
		t.Fatalf("GET _api/doc/export?format=docx with canEdit=false returned %d (%d bytes)", recExp.Code, recExp.Body.Len())
	}

	// 2. Authorized mutations (canEdit = true)
	if rec := callAPI(http.MethodPost, "_api/doc/title", `{"title":"正式发布方案"}`, true); rec.Code != http.StatusOK {
		t.Fatalf("POST _api/doc/title failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := callAPI(http.MethodPost, "_api/doc/write", `{"tabId":"main","tabTitle":"核心章节","markdown":"# 核心章节\n\n初始段落内容。\n"}`, true); rec.Code != http.StatusOK {
		t.Fatalf("POST _api/doc/write failed: %d %s", rec.Code, rec.Body.String())
	}

	recSug := callAPI(http.MethodPost, "_api/doc/suggest", `{"tabId":"main","original":"初始段落内容。","replacement":"经过评审修订后的正式段落内容。","rationale":"措辞更严谨"}`, true)
	if recSug.Code != http.StatusOK {
		t.Fatalf("POST _api/doc/suggest failed: %d %s", recSug.Code, recSug.Body.String())
	}
	var sugResp struct {
		Suggestion Suggestion `json:"suggestion"`
	}
	if err := json.Unmarshal(recSug.Body.Bytes(), &sugResp); err != nil || sugResp.Suggestion.ID == "" {
		t.Fatalf("unmarshal suggest response: %v (%s)", err, recSug.Body.String())
	}

	recDec := callAPI(http.MethodPost, "_api/doc/decide", `{"id":"`+sugResp.Suggestion.ID+`","accept":true}`, true)
	if recDec.Code != http.StatusOK {
		t.Fatalf("POST _api/doc/decide failed: %d %s", recDec.Code, recDec.Body.String())
	}

	// Export Markdown & HTML & DOCX, then re-import DOCX via _api/doc/import
	recMD := callAPI(http.MethodGet, "_api/doc/export?format=md", "", true)
	if recMD.Code != http.StatusOK || !strings.Contains(recMD.Body.String(), "经过评审修订后的正式段落内容。") {
		t.Fatalf("export md mismatch: %d %s", recMD.Code, recMD.Body.String())
	}
	recHTML := callAPI(http.MethodGet, "_api/doc/export?format=html", "", true)
	if recHTML.Code != http.StatusOK || !strings.Contains(recHTML.Body.String(), "<h1>核心章节</h1>") {
		t.Fatalf("export html mismatch: %d %s", recHTML.Code, recHTML.Body.String())
	}
	recDOCX := callAPI(http.MethodGet, "_api/doc/export?format=docx", "", true)
	if recDOCX.Code != http.StatusOK {
		t.Fatalf("export docx failed: %d", recDOCX.Code)
	}

	impReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/_api/doc/import?name=备份副本.docx", bytes.NewReader(recDOCX.Body.Bytes()))
	impReq.Header.Set("Content-Type", "application/octet-stream")
	impRec := httptest.NewRecorder()
	if handled, _, serr := host.ServeAPI("_api/doc/import", impRec, impReq, "owner", "Owner", true); !handled || serr != nil || impRec.Code != http.StatusOK {
		t.Fatalf("POST _api/doc/import docx failed: handled=%v err=%v code=%d body=%s", handled, serr, impRec.Code, impRec.Body.String())
	}

	finalState, err := host.ReadState()
	if err != nil {
		t.Fatalf("final ReadState: %v", err)
	}
	if finalState.Title != "正式发布方案" || len(finalState.Tabs) != 2 {
		t.Fatalf("unexpected final state: title=%q tabs=%d", finalState.Title, len(finalState.Tabs))
	}
}
