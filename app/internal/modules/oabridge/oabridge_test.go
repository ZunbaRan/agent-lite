package oabridge

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/modelbroker"
)

type fakeSampleBroker struct{}

func (fakeSampleBroker) Capabilities(_ context.Context, _ modelbroker.Caller) modelbroker.Capabilities {
	return modelbroker.Capabilities{Available: true}
}

func (fakeSampleBroker) Complete(_ context.Context, _ modelbroker.Caller, _ modelbroker.ChatRequest) (modelbroker.ChatResponse, error) {
	return modelbroker.ChatResponse{Text: "hello studio", Tier: modelbroker.TierDefault}, nil
}

func (fakeSampleBroker) Stream(_ context.Context, _ modelbroker.Caller, _ modelbroker.ChatRequest, emit func(modelbroker.ChatEvent) error) error {
	_ = emit(modelbroker.ChatEvent{Type: "delta", Text: "Refined "})
	_ = emit(modelbroker.ChatEvent{Type: "delta", Text: "headline"})
	_ = emit(modelbroker.ChatEvent{Type: "done"})
	return nil
}

func (fakeSampleBroker) Usage(moduleID string, dailyLimit int) modelbroker.UsageSnapshot {
	return modelbroker.UsageSnapshot{ModuleID: moduleID, DailyTokenLimit: dailyLimit}
}

func TestAllSixStudioTypesAndPureGoEngines(t *testing.T) {
	tmp := t.TempDir()
	wakeCh := make(chan WakeEvent, 4)
	srv := NewServer(fakeSampleBroker{}, filepath.Join(tmp, "downloads"), func(ev WakeEvent) {
		wakeCh <- ev
	})
	defer srv.Close()

	// Verify built-in module pre-install works cleanly.
	modDir := filepath.Join(tmp, "modules")
	if err := EnsureBuiltinModuleInstalled(modDir, tmp, "0.10.0"); err != nil {
		t.Fatalf("EnsureBuiltinModuleInstalled: %v", err)
	}

	// 1. Test opening & checking all 6 studio types + serving their HTML entry pages.
	lbHandler := srv.LoopbackHandler(8787)
	for _, typ := range []string{TypeDesign, TypeDesignSystem, TypeSlides, TypeSheets, TypeWhiteboard, TypeCanvas, TypeVerify} {
		dir := filepath.Join(tmp, "ws", typ+"-demo")
		res, err := srv.Open(OpenRequest{
			Root:      dir,
			Type:      typ,
			Title:     "Demo " + typ,
			SessionID: "sess-" + typ,
			Create:    true,
		})
		if err != nil {
			t.Fatalf("Open(%s): %v", typ, err)
		}
		if DetectType(dir) != typ {
			t.Fatalf("DetectType(%s) = %q, want %q", dir, DetectType(dir), typ)
		}

		// Verify HTML page & _api/session load cleanly over loopback HTTP.
		pagePath := "/" + typ + "/" + res.Token + "/"
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787"+pagePath, nil)
		req.Host = "127.0.0.1:8787"
		rec := httptest.NewRecorder()
		lbHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, body = %s", pagePath, rec.Code, rec.Body.String())
		}
		if !strings.Contains(strings.ToLower(rec.Body.String()), "<html") {
			t.Fatalf("GET %s did not return HTML", pagePath)
		}

		sReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787"+pagePath+"_api/session", nil)
		sReq.Host = "127.0.0.1:8787"
		sRec := httptest.NewRecorder()
		lbHandler.ServeHTTP(sRec, sReq)
		if sRec.Code != http.StatusOK {
			t.Fatalf("GET %s_api/session status = %d", pagePath, sRec.Code)
		}
	}

	// Verify ScanWorkspaceArtifacts finds all 7 folders!
	found := ScanWorkspaceArtifacts(filepath.Join(tmp, "ws"))
	if len(found) != 7 {
		t.Fatalf("ScanWorkspaceArtifacts found %d artifacts, want 7", len(found))
	}

	// 2. Test Design System tokens.json -> tokens.css generation + installation into Design!
	dsRoot := filepath.Join(tmp, "ws", "design-system-demo")
	tokensJSON := `{
  "name": "Atelier",
  "version": 1,
  "color": {
    "themes": [{"id": "light", "name": "Light"}, {"id": "dark", "name": "Dark"}],
    "tokens": [
      {"name": "surface", "value": {"light": "#f8f6f1", "dark": "#181715"}, "usage": "Canvas surface."},
      {"name": "ink", "value": {"light": "#1e1c19", "dark": "#f2efe9"}, "usage": "Primary text."}
    ]
  },
  "spacing": {"tokens": [{"name": "space-4", "value": "16px", "usage": "Card padding."}]}
}
`
	readmeMD := "# Atelier Brand System\n\nWarm editorial craft.\n"
	if _, err := srv.WriteProjectFiles(dsRoot, map[string]*string{
		"tokens.json": &tokensJSON,
		"README.md":   &readmeMD,
	}); err != nil {
		t.Fatalf("WriteProjectFiles(ds): %v", err)
	}
	genFiles, err := srv.GenerateDesignSystem(dsRoot)
	if err != nil {
		t.Fatalf("GenerateDesignSystem: %v", err)
	}
	if len(genFiles) == 0 {
		t.Fatalf("expected generated files from GenerateDesignSystem")
	}
	tokensCSS, err := os.ReadFile(filepath.Join(dsRoot, "project", "tokens.css"))
	if err != nil || !strings.Contains(string(tokensCSS), "--surface:") {
		t.Fatalf("expected compiled --surface in tokens.css, got err=%v css=%q", err, string(tokensCSS))
	}

	designRoot := filepath.Join(tmp, "ws", "design-demo")
	mainDC := `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <title>Checkout</title>
  <script src="./support.js"></script>
  <link rel="stylesheet" href="./ds/atelier/tokens.css">
</head>
<body>
<x-dc>
<helmet>
  <style>body { margin: 0; background: var(--surface); color: var(--ink); }</style>
</helmet>
<div style="padding: 32px"><h1>{{headline}}</h1></div>
</x-dc>
<script type="text/x-dc" data-dc-script data-props='{"headline":{"editor":"text","default":"Checkout"}}'>
class Component extends DCLogic {
  renderVals() { return { headline: this.props.headline ?? 'Checkout' }; }
}
</script>
</body>
</html>`
	canvasJSON := `{"v":3,"createdOnFiles":{"v":1,"at":"2026-12-19T12:00:00Z"},"title":"Demo design","launch":{"view":"canvas"},"pages":[],"boards":{"Main.dc.html":{"x":0,"y":0,"w":1280,"h":800,"is_interactive":true},"Standard.html":{"x":1360,"y":0,"w":390,"h":844,"is_interactive":true}},"order":["Main.dc.html","Standard.html"],"notes":{},"designSystems":[]}`
	standardHTML := `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>原生 HTML5 画板</title></head><body><h1>无需 x-dc 的标准 HTML5 画板</h1></body></html>`
	if _, err := srv.WriteProjectFiles(designRoot, map[string]*string{
		"Main.dc.html":  &mainDC,
		"Standard.html": &standardHTML,
		"canvas.json":   &canvasJSON,
	}); err != nil {
		t.Fatalf("WriteProjectFiles(design): %v", err)
	}
	if tKey, _ := targetForStudioPath(TypeDesign, "project/Standard.html"); tKey != "board:Standard.html" {
		t.Fatalf("expected targetForStudioPath(design, project/Standard.html) = board:Standard.html, got %q", tKey)
	}
	if err := InstallDesignSystemInto(designRoot, dsRoot, "atelier"); err != nil {
		t.Fatalf("InstallDesignSystemInto: %v", err)
	}
	if _, err := os.Stat(filepath.Join(designRoot, "project", "ds", "atelier", "tokens.css")); err != nil {
		t.Fatalf("installed design system tokens.css missing: %v", err)
	}
	chk, err := srv.Check(designRoot)
	if err != nil {
		t.Fatalf("Check(design): %v", err)
	}
	if chk.Problems != 0 {
		t.Fatalf("Check(design) expected 0 problems, got %+v", chk)
	}

	// 3. Test Pure-Go WASM + goja Sheets formula calculation & CSV/XLSX export!
	sheetsRoot := filepath.Join(tmp, "ws", "sheets-demo")
	readInit, err := srv.AgentSheetRead(sheetsRoot, map[string]any{"kind": "readSheets"}, nil)
	if err != nil {
		t.Fatalf("AgentSheetRead(init): %v", err)
	}
	baseRev, _ := asInt(readInit["revision"])
	updRes, err := srv.AgentSheetUpdate(sheetsRoot, map[string]any{
		"kind": "applyEdits",
		"base": baseRev,
		"edits": []any{
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Sheet1",
				"topLeft": "A1",
				"rows": []any{
					[]any{"Quarter", "Revenue", "Cost", "Profit"},
					[]any{"Q1", 125000, 82000, "=B2-C2"},
					[]any{"Q2", 148000, 89000, "=B3-C3"},
					[]any{"Total", "=SUM(B2:B3)", "=SUM(C2:C3)", "=D2+D3"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("AgentSheetUpdate: %v", err)
	}
	if rev, _ := asInt(updRes["revision"]); rev <= baseRev {
		t.Fatalf("expected revision > %d, got %v", baseRev, updRes)
	}
	csvPath, err := srv.AgentSheetExport(sheetsRoot, "csv", "Sheet1", "")
	if err != nil {
		t.Fatalf("AgentSheetExport(csv): %v", err)
	}
	csvRaw, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatalf("read exported csv: %v", err)
	}
	if !strings.Contains(string(csvRaw), "273000") || !strings.Contains(string(csvRaw), "43000") {
		t.Fatalf("expected evaluated Excel formula totals 273000 & 43000 in CSV, got:\n%s", string(csvRaw))
	}
	xlsxPath, err := srv.AgentSheetExport(sheetsRoot, "xlsx", "", "")
	if err != nil {
		t.Fatalf("AgentSheetExport(xlsx): %v", err)
	}
	if st, err := os.Stat(xlsxPath); err != nil || st.Size() < 500 {
		t.Fatalf("expected valid exported .xlsx file, err=%v", err)
	}

	// 4. Test Whiteboard DB write, shorthand-to-canonical normalization & check!
	wbRoot := filepath.Join(tmp, "ws", "whiteboard-demo")
	if _, err := srv.AgentDBWrite(wbRoot, []DbWriteOp{
		{
			Op:   "set",
			Path: "elements/n1",
			Data: map[string]any{"id": "n1", "type": "rectangle", "x": 100, "y": 100, "w": 200, "h": 90, "text": "Pure Go", "fill": "blue"},
		},
		{
			Op:   "set",
			Path: "elements/n2",
			Data: map[string]any{"type": "shape", "kind": "rounded", "x": 380, "y": 100, "w": 200, "h": 90, "text": "oabridge", "color": "green"},
		},
		{
			Op:   "set",
			Path: "elements/a1",
			Data: map[string]any{"id": "a1", "type": "arrow", "start": map[string]any{"id": "n1"}, "end": map[string]any{"id": "n2"}, "text": "HTTP + SSE"},
		},
		{
			Op:    "update",
			Path:  "board/meta",
			Patch: map[string]any{"order": []any{"n1", "n2", "a1"}},
		},
	}); err != nil {
		t.Fatalf("AgentDBWrite: %v", err)
	}
	docVal, err := srv.AgentDBRead(wbRoot, "elements/n1")
	if err != nil || docVal == nil {
		t.Fatalf("AgentDBRead: err=%v val=%v", err, docVal)
	}
	if n1Map, _ := docVal.(map[string]any); n1Map["type"] != "shape" || n1Map["kind"] != "rect" || n1Map["color"] != "blue" {
		t.Fatalf("expected canonical normalized whiteboard shape, got %+v", docVal)
	}
	a1Val, err := srv.AgentDBRead(wbRoot, "elements/a1")
	if err != nil || a1Val == nil {
		t.Fatalf("AgentDBRead(a1): err=%v val=%v", err, a1Val)
	}
	if a1Map, _ := a1Val.(map[string]any); a1Map["from"] != "n1" || a1Map["to"] != "n2" || a1Map["label"] != "HTTP + SSE" {
		t.Fatalf("expected canonical normalized whiteboard arrow, got %+v", a1Val)
	}
	wbChk, err := srv.Check(wbRoot)
	if err != nil || wbChk.Problems != 0 {
		t.Fatalf("Check(whiteboard) expected 0 problems, err=%v res=%+v", err, wbChk)
	}

	// 4b. Test Pure-Go Slides PowerPoint (.pptx) export via AgentSlidesExport and _api/slides/export!
	slidesRoot := filepath.Join(tmp, "ws", "slides-demo")
	pptxPath, err := srv.AgentSlidesExport(slidesRoot, "")
	if err != nil {
		t.Fatalf("AgentSlidesExport: %v", err)
	}
	pptxRaw, err := os.ReadFile(pptxPath)
	if err != nil || len(pptxRaw) < 1024 {
		t.Fatalf("expected valid exported .pptx archive, err=%v len=%d", err, len(pptxRaw))
	}
	pzr, err := zip.NewReader(bytes.NewReader(pptxRaw), int64(len(pptxRaw)))
	if err != nil {
		t.Fatalf("open exported .pptx zip: %v", err)
	}
	var hasPresXML, hasSlide1XML bool
	for _, zf := range pzr.File {
		if zf.Name == "ppt/presentation.xml" {
			hasPresXML = true
		}
		if zf.Name == "ppt/slides/slide1.xml" {
			hasSlide1XML = true
		}
	}
	if !hasPresXML || !hasSlide1XML {
		t.Fatalf("exported .pptx missing ppt/presentation.xml (%v) or ppt/slides/slide1.xml (%v)", hasPresXML, hasSlide1XML)
	}
	slidesArt, _ := srv.GetByRoot(slidesRoot)
	pptxHTTPReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/slides/"+slidesArt.Token+"/_api/slides/export?format=pptx", nil)
	pptxHTTPReq.Host = "127.0.0.1:8787"
	pptxHTTPRec := httptest.NewRecorder()
	lbHandler.ServeHTTP(pptxHTTPRec, pptxHTTPReq)
	if pptxHTTPRec.Code != http.StatusOK || pptxHTTPRec.Body.Len() < 1024 {
		t.Fatalf("GET _api/slides/export failed: status=%d len=%d", pptxHTTPRec.Code, pptxHTTPRec.Body.Len())
	}

	// Test POST _api/ds/generate HTTP endpoint
	dsArt, _ := srv.GetByRoot(dsRoot)
	dsGenReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/design-system/"+dsArt.Token+"/_api/ds/generate", strings.NewReader("{}"))
	dsGenReq.Host = "127.0.0.1:8787"
	dsGenRec := httptest.NewRecorder()
	lbHandler.ServeHTTP(dsGenRec, dsGenReq)
	if dsGenRec.Code != http.StatusOK || !strings.Contains(dsGenRec.Body.String(), `"ok":true`) {
		t.Fatalf("POST _api/ds/generate failed: status=%d body=%s", dsGenRec.Code, dsGenRec.Body.String())
	}

	// 5. Test HostBroker `_api/sample` NDJSON streaming + path-traversal & ifMatch 409 conflict!
	designArt, _ := srv.GetByRoot(designRoot)
	designBase := "http://127.0.0.1:8787/design/" + designArt.Token + "/"

	// Path traversal attempt on _api/file must return 400
	travReq := httptest.NewRequest(http.MethodGet, designBase+"_api/file?path="+url.QueryEscape("../comments.json"), nil)
	travReq.Host = "127.0.0.1:8787"
	travRec := httptest.NewRecorder()
	lbHandler.ServeHTTP(travRec, travReq)
	if travRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on path traversal, got %d", travRec.Code)
	}

	// Optimistic concurrency conflict (wrong ifMatch) must return 409
	staleHash := strings.Repeat("0", 64)
	newTxt := "conflict"
	pubBody, _ := json.Marshal(map[string]any{
		"client": "c1",
		"files": map[string]any{
			"project/Main.dc.html": PublishFileInput{Content: &newTxt, IfMatch: &staleHash},
		},
	})
	cReq := httptest.NewRequest(http.MethodPost, designBase+"_api/publish", bytes.NewReader(pubBody))
	cReq.Host = "127.0.0.1:8787"
	cRec := httptest.NewRecorder()
	lbHandler.ServeHTTP(cRec, cReq)
	if cRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict on stale ifMatch, got %d: %s", cRec.Code, cRec.Body.String())
	}

	// HostBroker `_api/sample` NDJSON stream
	smpBody, _ := json.Marshal(map[string]any{
		"client":    "c1",
		"input":     "Polish CTA copy",
		"modelTier": "default",
	})
	smpReq := httptest.NewRequest(http.MethodPost, designBase+"_api/sample", bytes.NewReader(smpBody))
	smpReq.Host = "127.0.0.1:8787"
	smpRec := httptest.NewRecorder()
	lbHandler.ServeHTTP(smpRec, smpReq)
	if smpRec.Code != http.StatusOK || !strings.Contains(smpRec.Body.String(), `"Refined headline"`) {
		t.Fatalf("unexpected _api/sample NDJSON output (%d): %s", smpRec.Code, smpRec.Body.String())
	}

	// 6. Test LAN Intranet Review Default Role (`commenter`) vs `editor` Toggle + Red-Pen Annotation Wakeup!
	shareInfo, err := srv.SetLANShare(designRoot, true, RoleCommenter, false)
	if err != nil {
		t.Fatalf("SetLANShare: %v", err)
	}
	if !shareInfo.Enabled || shareInfo.Role != RoleCommenter || shareInfo.AllowEdit {
		t.Fatalf("unexpected shareInfo: %+v", shareInfo)
	}

	lanHandler := srv.LANHandler(9797)
	// Join via POST /s/<shareToken>
	joinReq := httptest.NewRequest(http.MethodPost, "http://192.168.1.10:9797/s/"+shareInfo.Token, strings.NewReader("name="+url.QueryEscape("设计评审-小林")))
	joinReq.Host = "192.168.1.10:9797"
	joinRec := httptest.NewRecorder()
	lanHandler.ServeHTTP(joinRec, joinReq)
	if joinRec.Code != http.StatusSeeOther {
		t.Fatalf("LAN join expected 303, got %d", joinRec.Code)
	}
	cookies := joinRec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected guest cookie on LAN join")
	}

	lanDesignBase := "http://192.168.1.10:9797/design/" + designArt.Token + "/"

	// LAN `commenter` trying to overwrite source file via `_api/publish` MUST be blocked (403)!
	lanPubBody, _ := json.Marshal(map[string]any{
		"client": "lan1",
		"files":  map[string]any{"project/Main.dc.html": map[string]any{"content": "hacked"}},
	})
	lanPubReq := httptest.NewRequest(http.MethodPost, lanDesignBase+"_api/publish", bytes.NewReader(lanPubBody))
	lanPubReq.Host = "192.168.1.10:9797"
	lanPubReq.AddCookie(cookies[0])
	lanPubRec := httptest.NewRecorder()
	lanHandler.ServeHTTP(lanPubRec, lanPubReq)
	if lanPubRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when LAN commenter attempts _api/publish, got %d", lanPubRec.Code)
	}

	// LAN `commenter` creating a red-pen annotated comment & sending to Agent MUST succeed!
	fakePNG := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	cmtBody, _ := json.Marshal(map[string]any{
		"input": map[string]any{
			"anchor": "Main.dc.html#1:0",
			"label":  "Checkout Header",
			"text":   "这个主按钮改成暖陶土色并加大圆角",
			"to":     []string{"agent"},
			"annotation": map[string]any{
				"version": 1,
				"space":   map[string]any{"kind": "design-canvas", "unit": "px", "board": "Main.dc.html"},
				"frame":   map[string]any{"x": 10, "y": 20, "w": 640, "h": 360},
				"picture": map[string]any{
					"png":    base64.StdEncoding.EncodeToString(fakePNG),
					"width":  640,
					"height": 360,
				},
				"marks": []any{map[string]any{"kind": "box", "id": "m1", "x": 20, "y": 30, "w": 120, "h": 44, "color": "#e03e36"}},
			},
		},
	})
	cmtReq := httptest.NewRequest(http.MethodPost, lanDesignBase+"_api/comments/create", bytes.NewReader(cmtBody))
	cmtReq.Host = "192.168.1.10:9797"
	cmtReq.AddCookie(cookies[0])
	cmtRec := httptest.NewRecorder()
	lanHandler.ServeHTTP(cmtRec, cmtReq)
	if cmtRec.Code != http.StatusOK {
		t.Fatalf("LAN commenter _api/comments/create failed (%d): %s", cmtRec.Code, cmtRec.Body.String())
	}
	var createdThread struct {
		Thread CommentThread `json:"thread"`
	}
	_ = json.Unmarshal(cmtRec.Body.Bytes(), &createdThread)
	if createdThread.Thread.ID == "" || len(createdThread.Thread.Messages) == 0 {
		t.Fatalf("missing created thread ID")
	}
	createdMsg := createdThread.Thread.Messages[0]
	if createdMsg.Annotation == nil || createdMsg.Annotation.Space == nil || createdMsg.Annotation.Picture == nil || createdMsg.Annotation.Picture.File != "marked.png" {
		t.Fatalf("expected canonical CommentAnnotation with space & marked.png, got %+v", createdMsg.Annotation)
	}
	assetReq := httptest.NewRequest(http.MethodGet, lanDesignBase+"_api/comments/asset?thread="+url.QueryEscape(createdThread.Thread.ID)+"&message="+url.QueryEscape(createdMsg.ID)+"&file=marked.png", nil)
	assetReq.Host = "192.168.1.10:9797"
	assetReq.AddCookie(cookies[0])
	assetRec := httptest.NewRecorder()
	lanHandler.ServeHTTP(assetRec, assetReq)
	if assetRec.Code != http.StatusOK || !bytes.Equal(assetRec.Body.Bytes(), fakePNG) {
		t.Fatalf("expected 200 PNG from _api/comments/asset, got %d (%d bytes)", assetRec.Code, assetRec.Body.Len())
	}

	// Send thread to owner's Agent session!
	sendBody, _ := json.Marshal(map[string]any{
		"threadId": createdThread.Thread.ID,
		"userText": "这个主按钮改成暖陶土色并加大圆角",
	})
	sendReq := httptest.NewRequest(http.MethodPost, lanDesignBase+"_api/comments/send", bytes.NewReader(sendBody))
	sendReq.Host = "192.168.1.10:9797"
	sendReq.AddCookie(cookies[0])
	sendRec := httptest.NewRecorder()
	lanHandler.ServeHTTP(sendRec, sendReq)
	if sendRec.Code != http.StatusOK {
		t.Fatalf("LAN commenter _api/comments/send failed (%d): %s", sendRec.Code, sendRec.Body.String())
	}

	select {
	case wake := <-wakeCh:
		if wake.SessionID != "sess-design" || wake.SenderName != "设计评审-小林" || len(wake.ImagePaths) != 1 {
			t.Fatalf("unexpected WakeEvent: %+v", wake)
		}
		if !strings.Contains(wake.Prompt, "Main.dc.html#1:0") {
			t.Fatalf("expected DOM anchor in wake prompt, got:\n%s", wake.Prompt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WakeEvent from LAN comment send")
	}

	// Toggle LAN share to `editor` (Allow Co-Editing) -> now `_api/publish` succeeds, while `_api/sample` stays blocked!
	if _, err := srv.SetLANShare(designRoot, true, RoleEditor, false); err != nil {
		t.Fatalf("SetLANShare(editor): %v", err)
	}
	coEditBody, _ := json.Marshal(map[string]any{
		"client": "lan1",
		"files":  map[string]any{"project/CoEdit.dc.html": map[string]any{"content": "<!doctype html><p>Co-edited</p>"}},
	})
	coReq := httptest.NewRequest(http.MethodPost, lanDesignBase+"_api/publish", bytes.NewReader(coEditBody))
	coReq.Host = "192.168.1.10:9797"
	coReq.AddCookie(cookies[0])
	coRec := httptest.NewRecorder()
	lanHandler.ServeHTTP(coRec, coReq)
	if coRec.Code != http.StatusOK {
		t.Fatalf("expected 200 when LAN editor publishes, got %d: %s", coRec.Code, coRec.Body.String())
	}

	// LAN guest even in `editor` role MUST NOT access owner's LLM `_api/sample`!
	lanSmpReq := httptest.NewRequest(http.MethodPost, lanDesignBase+"_api/sample", bytes.NewReader(smpBody))
	lanSmpReq.Host = "192.168.1.10:9797"
	lanSmpReq.AddCookie(cookies[0])
	lanSmpRec := httptest.NewRecorder()
	lanHandler.ServeHTTP(lanSmpRec, lanSmpReq)
	if lanSmpRec.Code != http.StatusForbidden {
		body, _ := io.ReadAll(lanSmpRec.Body)
		t.Fatalf("expected 403 on LAN guest _api/sample, got %d: %s", lanSmpRec.Code, string(body))
	}
}

func TestHostSkinThemeBridgeInjection(t *testing.T) {
	tmp := t.TempDir()
	srv := NewServer(nil, filepath.Join(tmp, "downloads"), nil)
	defer srv.Close()

	srv.SetHostSkin("softdark")
	if srv.HostSkin() != "softdark" || StudioBackgroundForSkin("softdark") != "#1E1E22" {
		t.Fatalf("unexpected softdark skin normalization: %q / %q", srv.HostSkin(), StudioBackgroundForSkin("softdark"))
	}

	lbHandler := srv.LoopbackHandler(8788)
	for _, typ := range []string{TypeDesign, TypeDesignSystem, TypeSlides, TypeSheets, TypeWhiteboard, TypeCanvas, TypeVerify} {
		res, err := srv.Open(OpenRequest{
			Root:   filepath.Join(tmp, typ+"-skin"),
			Type:   typ,
			Title:  "Skin Test " + typ,
			Create: true,
		})
		if err != nil {
			t.Fatalf("Open(%s): %v", typ, err)
		}
		if !strings.Contains(res.ViewURL, "al_skin=softdark") {
			t.Fatalf("expected al_skin=softdark in ViewURL for %s, got %q", typ, res.ViewURL)
		}
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8788/"+typ+"/"+res.Token+"/", nil)
		req.Host = "127.0.0.1:8788"
		rec := httptest.NewRecorder()
		lbHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET editor %s status=%d", typ, rec.Code)
		}
		html := rec.Body.String()
		for _, want := range []string{
			`id="__agentlite_theme_bridge__"`,
			`window.__AGENTLITE_SET_SKIN__`,
			`id="__agentlite_studio_theme__"`,
			`html:root[data-theme][data-al-skin="softdark"]`,
			`"softdark"`,
			`lang=zh-Hans`,
		} {
			if want == `lang=zh-Hans` {
				if !strings.Contains(res.ViewURL, want) {
					t.Fatalf("editor %s ViewURL missing %q: %q", typ, want, res.ViewURL)
				}
				continue
			}
			if !strings.Contains(html, want) {
				t.Fatalf("editor %s HTML missing %q", typ, want)
			}
		}
	}
}
