package mcpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/artifact"
)

func buildZipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeMinimalDOCX(t *testing.T, paragraphs []string) []byte {
	t.Helper()
	var body strings.Builder
	for _, p := range paragraphs {
		body.WriteString("<w:p><w:r><w:t>" + p + "</w:t></w:r></w:p>")
	}
	return buildZipBytes(t, map[string]string{
		"word/document.xml": `<?xml version="1.0" encoding="UTF-8"?>` +
			`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` +
			body.String() + `</w:body></w:document>`,
	})
}

func makeMinimalPPTX(t *testing.T, slideParagraphs []string) []byte {
	t.Helper()
	var paras strings.Builder
	for _, p := range slideParagraphs {
		paras.WriteString(`<a:p><a:r><a:t>` + p + `</a:t></a:r></a:p>`)
	}
	shapeXML := ""
	if len(slideParagraphs) > 0 {
		shapeXML = `<p:sp>` +
			`<p:nvSpPr><p:cNvPr id="2" name="Text 1"/><p:cNvSpPr/><p:nvPr/></p:nvSpPr>` +
			`<p:spPr><a:xfrm><a:off x="457200" y="457200"/><a:ext cx="8229600" cy="4572000"/></a:xfrm></p:spPr>` +
			`<p:txBody><a:bodyPr/><a:lstStyle/>` + paras.String() + `</p:txBody>` +
			`</p:sp>`
	}
	return buildZipBytes(t, map[string]string{
		"ppt/presentation.xml": `<?xml version="1.0" encoding="UTF-8"?>` +
			`<p:presentation xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">` +
			`<p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst>` +
			`<p:sldSz cx="12192000" cy="6858000"/>` +
			`</p:presentation>`,
		"ppt/_rels/presentation.xml.rels": `<?xml version="1.0" encoding="UTF-8"?>` +
			`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/>` +
			`</Relationships>`,
		"ppt/slides/slide1.xml": `<?xml version="1.0" encoding="UTF-8"?>` +
			`<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">` +
			`<p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>` +
			shapeXML +
			`</p:spTree></p:cSld></p:sld>`,
	})
}

func makeMinimalXLSX(t *testing.T, sheetName string, cellValue string) []byte {
	t.Helper()
	sheetData := `<sheetData/>`
	if cellValue != "" {
		sheetData = `<sheetData><row r="1"><c r="A1" t="inlineStr"><is><t>` + cellValue + `</t></is></c></row></sheetData>`
	}
	return buildZipBytes(t, map[string]string{
		"xl/workbook.xml": `<?xml version="1.0" encoding="UTF-8"?>` +
			`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
			`<sheets><sheet name="` + sheetName + `" sheetId="1" r:id="rId1"/></sheets>` +
			`</workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8"?>` +
			`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
			`</Relationships>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8"?>` +
			`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
			sheetData + `</worksheet>`,
	})
}

func TestSendWidget_DeliveryArtifactAndLimits(t *testing.T) {
	s := artifactServer(t)
	inv := Invocation{SessionID: "sess-widget", TurnID: "turn-9", ToolCallID: "tc-w1", Principal: "agent"}
	s.SetInvocationResolver(func(context.Context) Invocation { return inv })

	var delivered []artifact.DeliveryRecord
	s.SetDeliveryHandler(func(rec artifact.DeliveryRecord) {
		delivered = append(delivered, rec)
	})
	var opened [][4]string
	s.SetArtifactOpener(func(sid, aid, rid, mode string) {
		opened = append(opened, [4]string{sid, aid, rid, mode})
	})

	studioCS := connectMCPServer(t, s.StudioMCP())
	workerCS := connectMCPServer(t, s.WorkerMCP())

	// WorkerMCP must NOT expose send_widget.
	wTools := listServerToolNames(t, s.WorkerMCP())
	if wTools["send_widget"] {
		t.Fatalf("WorkerMCP must not expose foreground tool send_widget")
	}
	if !wTools["image_ocr"] || !wTools["artifact_visual_qa"] {
		t.Fatalf("WorkerMCP must expose read-only image_ocr and artifact_visual_qa, got ocr=%v qa=%v", wTools["image_ocr"], wTools["artifact_visual_qa"])
	}
	if _, wCallErr := workerCS.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "send_widget",
		Arguments: map[string]any{"title": "X", "html": "<p>x</p>"},
	}); wCallErr == nil {
		t.Fatalf("expected WorkerMCP send_widget call to fail as unknown tool")
	}
	if res, _, _ := s.sendWidget(withBGWorker(context.Background()), sendWidgetInput{Title: "X", HTML: "<p>x</p>"}); res == nil || !res.IsError {
		t.Fatalf("expected direct sendWidget handler to block bgworker context")
	}

	// Validation: empty title, empty html, > 512 KiB html.
	if _, isErr := call(t, studioCS, "send_widget", map[string]any{"title": "  ", "html": "<p>ok</p>"}); !isErr {
		t.Fatalf("expected empty title rejection")
	}
	if _, isErr := call(t, studioCS, "send_widget", map[string]any{"title": "Calc", "html": "   "}); !isErr {
		t.Fatalf("expected empty html rejection")
	}
	hugeHTML := "<div>" + strings.Repeat("a", maxWidgetHTMLBytes) + "</div>"
	if txt, isErr := call(t, studioCS, "send_widget", map[string]any{"title": "Huge", "html": hugeHTML}); !isErr || !strings.Contains(txt, "512 KiB") {
		t.Fatalf("expected >512KiB rejection, got isErr=%v txt=%q", isErr, txt)
	}

	// Valid interactive HTML widget creates versioned artifact, records delivery capsule, and triggers preview open.
	widgetSrc := `<!doctype html><html><body><button onclick="window.sendPrompt('Recompute scenario B')">Scenario B</button></body></html>`
	out := artifactCall(t, studioCS, "send_widget", map[string]any{
		"title":   "ROI Simulator",
		"html":    widgetSrc,
		"caption": "Interactive scenario calculator",
	})
	artID, _ := out["artifact_id"].(string)
	revID, _ := out["revision_id"].(string)
	delivID, _ := out["delivery_id"].(string)
	if artID == "" || revID == "" || delivID == "" || out["kind"] != "html" || out["widget"] != true {
		t.Fatalf("unexpected send_widget receipt: %#v", out)
	}

	art, err := s.artifactSvc.Get(artID)
	if err != nil {
		t.Fatal(err)
	}
	if art.Kind != "html" || art.MIME != "text/html" || art.SessionID != "sess-widget" {
		t.Fatalf("unexpected stored widget artifact: %+v", art)
	}
	revs, err := s.artifactSvc.Versions(artID)
	if err != nil || len(revs) != 1 || !strings.Contains(revs[0].Note, "window.sendPrompt") {
		t.Fatalf("expected widget revision metadata marking window.sendPrompt, got %+v err=%v", revs, err)
	}
	storedBytes, err := s.artifactSvc.ReadContent(artID, revID)
	if err != nil || string(storedBytes) != widgetSrc {
		t.Fatalf("stored widget HTML mismatch: %v %q", err, string(storedBytes))
	}

	if len(delivered) != 1 || delivered[0].Kind != artifact.DeliveryArtifact || delivered[0].ArtifactID != artID || delivered[0].Caption != "Interactive scenario calculator" {
		t.Fatalf("expected inline DeliveryArtifact capsule, got %+v", delivered)
	}
	if len(opened) != 1 || opened[0] != [4]string{"sess-widget", artID, revID, "preview"} {
		t.Fatalf("expected preview opener invocation, got %+v", opened)
	}
}

func TestImageOCR_WorkspaceAndArtifactScope(t *testing.T) {
	s := artifactServer(t)
	wsRoot := s.memStore.Root()
	imgPath := filepath.Join(wsRoot, "receipt.png")
	if err := os.WriteFile(imgPath, []byte("fake-png-bytes"), 0600); err != nil {
		t.Fatal(err)
	}

	inv := Invocation{SessionID: "sess-ocr", WorkDir: wsRoot, Principal: "agent"}
	s.SetInvocationResolver(func(context.Context) Invocation { return inv })
	studioCS := connectMCPServer(t, s.StudioMCP())
	workerCS := scopedClient(t, s.WorkerMCP(), inv)

	// 1. Helpful fallback error when SetVisionOCR is not configured.
	txt, isErr := call(t, studioCS, "image_ocr", map[string]any{"path": "receipt.png"})
	if !isErr || !strings.Contains(strings.ToLower(txt), "unavailable") {
		t.Fatalf("expected helpful unavailable fallback error, got isErr=%v txt=%q", isErr, txt)
	}

	// 2. Wire OCR callback and verify path + artifact_id + worker execution + path-traversal blocking.
	var gotLangs []string
	var gotBytes []byte
	s.SetVisionOCR(func(_ context.Context, p string, raw []byte, langs []string) (string, error) {
		gotBytes = append([]byte(nil), raw...)
		gotLangs = append([]string(nil), langs...)
		return "Invoice #2049\r\nTotal: ¥1,280.00\r\nPaid\n\n", nil
	})

	out := artifactCall(t, studioCS, "image_ocr", map[string]any{
		"path":      "receipt.png",
		"languages": []string{"zh-Hans", " en-US "},
	})
	if out["text"] != "Invoice #2049\nTotal: ¥1,280.00\nPaid" || out["line_count"] != float64(3) && out["line_count"] != 3 {
		t.Fatalf("unexpected OCR output: %#v", out)
	}
	if string(gotBytes) != "fake-png-bytes" || strings.Join(gotLangs, ",") != "zh-Hans,en-US" {
		t.Fatalf("OCR callback args mismatch: bytes=%q langs=%v", string(gotBytes), gotLangs)
	}

	// Traversal outside workspace must be blocked.
	outsideFile := filepath.Join(t.TempDir(), "secret.png")
	_ = os.WriteFile(outsideFile, []byte("secret"), 0600)
	for _, bad := range []string{"../secret.png", outsideFile} {
		if _, badErr := call(t, studioCS, "image_ocr", map[string]any{"path": bad}); !badErr {
			t.Fatalf("expected path escape %q to be rejected", bad)
		}
	}

	// Artifact OCR + WorkerMCP access + cross-session isolation.
	artA, err := s.artifactSvc.Create(artifact.CreateInput{
		Kind: "image", Title: "scan.png", MIME: "image/png", SessionID: "sess-ocr", Content: []byte("art-image-data"),
	})
	if err != nil {
		t.Fatal(err)
	}
	wTxt, wErr := call(t, workerCS, "image_ocr", map[string]any{"artifact_id": artA.ID})
	if wErr || !strings.Contains(wTxt, "OCR (3 lines):") || string(gotBytes) != "art-image-data" {
		t.Fatalf("WorkerMCP image_ocr failed: wErr=%v wTxt=%q bytes=%q", wErr, wTxt, string(gotBytes))
	}

	otherArt, err := s.artifactSvc.Create(artifact.CreateInput{
		Kind: "image", Title: "private.png", MIME: "image/png", SessionID: "other-session", Content: []byte("private"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, crossErr := call(t, studioCS, "image_ocr", map[string]any{"artifact_id": otherArt.ID}); !crossErr {
		t.Fatalf("expected cross-session artifact_id OCR to fail closed")
	}
}

func TestArtifactVisualQA_StructuralChecksAndOutOfBandVision(t *testing.T) {
	s := artifactServer(t)
	wsRoot := s.memStore.Root()
	inv := Invocation{SessionID: "sess-qa", WorkDir: wsRoot, Principal: "agent"}
	s.SetInvocationResolver(func(context.Context) Invocation { return inv })
	studioCS := connectMCPServer(t, s.StudioMCP())
	workerCS := scopedClient(t, s.WorkerMCP(), inv)

	runQAFile := func(name string, data []byte, checklist string) map[string]any {
		t.Helper()
		full := filepath.Join(wsRoot, name)
		if err := os.WriteFile(full, data, 0600); err != nil {
			t.Fatal(err)
		}
		args := map[string]any{"path": name}
		if checklist != "" {
			args["checklist"] = checklist
		}
		txt, isErr := call(t, studioCS, "artifact_visual_qa", args)
		if isErr {
			t.Fatalf("artifact_visual_qa(%s) unexpected error: %s", name, txt)
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(txt), &parsed); err != nil {
			t.Fatalf("unmarshal QA JSON %q: %v", txt, err)
		}
		return parsed
	}

	joinedIssues := func(m map[string]any) string {
		raw, _ := m["issues"].([]any)
		parts := make([]string, 0, len(raw))
		for _, it := range raw {
			if s, ok := it.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " | ")
	}

	// 1. Clean HTML widget with JS DOM string template + overflow-x table passes.
	cleanHTML := `<!doctype html><html><head><style>.wrap{overflow-x:auto;max-width:100%}</style></head><body>` +
		`<h1>Quarterly Metrics</h1>` +
		`<div class="wrap"><table><tr><th>A</th><th>B</th><th>C</th><th>D</th><th>E</th><th>F</th></tr></table></div>` +
		`<script>const tmpl = '<img src="' + 'data:image/gif;base64,R0lGODlhAQABAAAAACw=' + '">';</script>` +
		`</body></html>`
	rep := runQAFile("clean.html", []byte(cleanHTML), "")
	if rep["passed"] != true {
		t.Fatalf("expected clean HTML to pass QA, got %#v", rep)
	}

	// 2. Broken HTML: empty body, unclosed <script>/<style>, unresolved local src, wide table lacking overflow-x.
	emptyHTML := `<!doctype html><html><head><style>body{margin:0}</style></head><body>   </body></html>`
	if r := runQAFile("empty.html", []byte(emptyHTML), ""); r["passed"] != false || !strings.Contains(joinedIssues(r), "empty HTML body") {
		t.Fatalf("expected empty HTML body issue, got %#v", r)
	}

	flawedHTML := `<html><head><style>.card{color:red}</head><body>` +
		`<img src="./missing-chart.png">` +
		`<table><tr><td>1</td><td>2</td><td>3</td><td>4</td><td>5</td><td>6</td></tr></table>` +
		`<script>console.log("oops")` +
		`</body></html>`
	flawedRep := runQAFile("flawed.html", []byte(flawedHTML), "")
	issuesStr := joinedIssues(flawedRep)
	for _, want := range []string{"unclosed <style>", "unclosed <script>", "unresolved local src", "overflow-x"} {
		if !strings.Contains(issuesStr, want) {
			t.Fatalf("expected HTML QA issue %q, got %s", want, issuesStr)
		}
	}

	// 3. SVG & Mermaid checks.
	if r := runQAFile("good.svg", []byte(`<svg viewBox="0 0 100 40"><rect width="80" height="20"/></svg>`), ""); r["passed"] != true {
		t.Fatalf("expected valid SVG to pass, got %#v", r)
	}
	if r := runQAFile("bad.svg", []byte(`<svg viewBox="0 0 100 40"></svg>`), ""); r["passed"] != false || !strings.Contains(joinedIssues(r), "empty SVG") {
		t.Fatalf("expected empty SVG failure, got %#v", r)
	}
	if r := runQAFile("good.mmd", []byte("flowchart TD\n  A[\"Input\"] --> B[\"Output\"]"), ""); r["passed"] != true {
		t.Fatalf("expected valid Mermaid to pass, got %#v", r)
	}
	if r := runQAFile("bad.mmd", []byte("not_a_diagram\n  foo"), ""); r["passed"] != false {
		t.Fatalf("expected invalid Mermaid to fail, got %#v", r)
	}

	// 4. DOCX checks.
	if r := runQAFile("good.docx", makeMinimalDOCX(t, []string{"Executive Summary", "Key findings."}), ""); r["passed"] != true {
		t.Fatalf("expected populated DOCX to pass, got %#v", r)
	}
	if r := runQAFile("empty.docx", makeMinimalDOCX(t, nil), ""); r["passed"] != false || !strings.Contains(joinedIssues(r), "empty DOCX") {
		t.Fatalf("expected empty DOCX failure, got %#v", r)
	}

	// 5. PPTX checks: clean slide vs >12 text blocks vs >450 chars.
	if r := runQAFile("good.pptx", makeMinimalPPTX(t, []string{"Q4 Strategy", "• Focus on enterprise retention", "• Reduce onboarding latency"}), ""); r["passed"] != true {
		t.Fatalf("expected concise PPTX slide to pass, got %#v", r)
	}
	var manyBlocks []string
	for i := range 14 {
		manyBlocks = append(manyBlocks, fmt.Sprintf("Bullet item %d", i+1))
	}
	if r := runQAFile("many_blocks.pptx", makeMinimalPPTX(t, manyBlocks), ""); r["passed"] != false || !strings.Contains(joinedIssues(r), "> 12") {
		t.Fatalf("expected overloaded PPTX (>12 blocks) failure, got %#v", r)
	}
	if r := runQAFile("long_copy.pptx", makeMinimalPPTX(t, []string{strings.Repeat("密", 460)}), ""); r["passed"] != false || !strings.Contains(joinedIssues(r), "> 450") {
		t.Fatalf("expected overloaded PPTX (>450 chars) failure, got %#v", r)
	}

	// 6. XLSX checks: populated vs empty sheet.
	if r := runQAFile("good.xlsx", makeMinimalXLSX(t, "Revenue", "128000"), ""); r["passed"] != true {
		t.Fatalf("expected populated XLSX to pass, got %#v", r)
	}
	if r := runQAFile("empty.xlsx", makeMinimalXLSX(t, "BlankTab", ""), ""); r["passed"] != false || !strings.Contains(joinedIssues(r), "empty sheet") {
		t.Fatalf("expected empty XLSX sheet failure, got %#v", r)
	}

	// 7. Combine structural QA with out-of-band SetArtifactVisualQA callback (including WorkerMCP!).
	artHTML, err := s.artifactSvc.Create(artifact.CreateInput{
		Kind: "html", Title: "dashboard.html", MIME: "text/html", SessionID: "sess-qa", Content: []byte(cleanHTML),
	})
	if err != nil {
		t.Fatal(err)
	}
	var gotChecklist, gotArtID, gotKind string
	s.SetArtifactVisualQA(func(_ context.Context, aid, _, kind, checklist string) (VisualQAReport, error) {
		gotArtID, gotKind, gotChecklist = aid, kind, checklist
		return VisualQAReport{
			Passed:      false,
			Issues:      []string{"legend overlaps right chart axis at 720px viewport"},
			Suggestions: []string{"stack legend below chart on narrow viewports"},
			OCRPreview:  "Quarterly Metrics",
			CheckedAt:   "2026-12-18T06:00:00Z",
		}, nil
	})

	wTxt, wErr := call(t, workerCS, "artifact_visual_qa", map[string]any{
		"artifact_id": artHTML.ID,
		"checklist":   "verify no legend overlap",
	})
	if wErr {
		t.Fatalf("WorkerMCP artifact_visual_qa failed: %s", wTxt)
	}
	var combined map[string]any
	if err := json.Unmarshal([]byte(wTxt), &combined); err != nil {
		t.Fatal(err)
	}
	if combined["passed"] != false || combined["ocr_preview"] != "Quarterly Metrics" || !strings.Contains(joinedIssues(combined), "legend overlaps") {
		t.Fatalf("expected out-of-band Vision QA findings merged cleanly, got %#v", combined)
	}
	if gotArtID != artHTML.ID || gotKind != "html" || gotChecklist != "verify no legend overlap" {
		t.Fatalf("unexpected callback args: id=%q kind=%q checklist=%q", gotArtID, gotKind, gotChecklist)
	}
}

func TestSendWidget_InlineAliasSuppressionAndSummaryFallback(t *testing.T) {
	s := artifactServer(t)
	inv := Invocation{SessionID: "sess-inline", TurnID: "turn-inline-1", ToolCallID: "tc-1", Principal: "agent"}
	s.SetInvocationResolver(func(context.Context) Invocation { return inv })

	capable := true
	s.SetInlineWidgetCapable(func(string) bool { return capable })

	var delivered []artifact.DeliveryRecord
	s.SetDeliveryHandler(func(rec artifact.DeliveryRecord) {
		delivered = append(delivered, rec)
	})
	openerCalls := 0
	s.SetArtifactOpener(func(_, _, _, _ string) {
		openerCalls++
	})

	studioCS := connectMCPServer(t, s.StudioMCP())

	// 1. Unknown display mode fails closed.
	if txt, isErr := call(t, studioCS, "send_widget", map[string]any{
		"title": "Bad", "html": "<div>x</div>", "display": "popup",
	}); !isErr || !strings.Contains(txt, "unsupported display") {
		t.Fatalf("expected unsupported display error, got isErr=%v txt=%q", isErr, txt)
	}

	// 2. Invalid alias pattern fails closed.
	if txt, isErr := call(t, studioCS, "send_widget", map[string]any{
		"title": "Bad ID", "html": "<div>x</div>", "display": "inline", "id": "../bad alias!",
	}); !isErr || !strings.Contains(txt, "invalid widget id") {
		t.Fatalf("expected invalid widget id error, got isErr=%v txt=%q", isErr, txt)
	}

	// 3. Two inline widgets in one turn: zero Preview opener calls, duplicate alias rejected, auto-alias assigned when omitted.
	out1 := artifactCall(t, studioCS, "send_widget", map[string]any{
		"title":   "Refund By Channel",
		"html":    "<div style='height:100vh'>chart 1</div>",
		"display": "inline",
		"id":      "refund-by-channel",
	})
	if out1["display"] != "inline" || out1["id"] != "refund-by-channel" {
		t.Fatalf("unexpected inline receipt 1: %#v", out1)
	}
	fence1, _ := out1["fence"].(string)
	if fence1 != "```al-widget\nrefund-by-channel\n```" {
		t.Fatalf("unexpected fence1: %q", fence1)
	}
	// Verify 100vh warning surfaced to the model.
	if _, hasWarn := out1["warnings"]; !hasWarn {
		t.Fatalf("expected 100vh warning in inline widget receipt, got %#v", out1)
	}

	// Duplicate alias in the same turn must be rejected clearly.
	if txt, isErr := call(t, studioCS, "send_widget", map[string]any{
		"title": "Dup", "html": "<div>dup</div>", "display": "inline", "id": "refund-by-channel",
	}); !isErr || !strings.Contains(txt, "duplicate widget id") {
		t.Fatalf("expected duplicate alias error in same turn, got isErr=%v txt=%q", isErr, txt)
	}

	// Omitted alias auto-assigns widget-1.
	out2 := artifactCall(t, studioCS, "send_widget", map[string]any{
		"title":   "Refund Rate",
		"html":    "<div>chart 2</div>",
		"display": "inline",
	})
	if out2["display"] != "inline" || out2["id"] != "widget-1" {
		t.Fatalf("expected auto-assigned widget-1, got %#v", out2)
	}
	if openerCalls != 0 {
		t.Fatalf("inline send_widget must NEVER auto-open Preview! openerCalls=%d", openerCalls)
	}
	if len(delivered) != 2 || delivered[0].Widget == nil || delivered[0].Widget.Alias != "refund-by-channel" || delivered[1].Widget.Alias != "widget-1" {
		t.Fatalf("unexpected stored WidgetMeta on deliveries: %+v", delivered)
	}

	// 4. When host inline switch is disabled, display degrades to "summary" without popping open Preview or proposing an inline fence.
	capable = false
	out3 := artifactCall(t, studioCS, "send_widget", map[string]any{
		"title":   "Fallback Chart",
		"html":    "<div>chart 3</div>",
		"display": "inline",
		"id":      "fallback-chart",
	})
	if out3["display"] != "summary" || openerCalls != 0 {
		t.Fatalf("expected summary fallback with 0 opener calls, got %#v openerCalls=%d", out3, openerCalls)
	}
	if fence3, _ := out3["fence"].(string); fence3 != "" {
		t.Fatalf("summary fallback must not propose an inline fence, got %q", fence3)
	}
}

func TestSendWidget_WorkbenchUnfinalizedDuplicateAndCrossTurnReuse(t *testing.T) {
	s := artifactServer(t)
	_, studio, _ := s.SessionServersForKind("wb-dup-check", "workbench")
	client := connectMCPServer(t, studio)

	// First call in unfinalized turn (EntryID == "") succeeds.
	txt1, isErr1 := call(t, client, "send_widget", map[string]any{
		"title": "Refund 1", "html": "<p>r1</p>", "display": "inline", "id": "refund",
	})
	if isErr1 {
		t.Fatalf("first send_widget unexpectedly failed: %s", txt1)
	}

	// Second call with the same alias before BindAssistantDelivery MUST fail.
	txt2, isErr2 := call(t, client, "send_widget", map[string]any{
		"title": "Refund 2", "html": "<p>r2</p>", "display": "inline", "id": "refund",
	})
	if !isErr2 || !strings.Contains(txt2, "duplicate widget id") {
		t.Fatalf("expected duplicate widget id rejection in unfinalized workbench turn, got isErr=%v txt=%q", isErr2, txt2)
	}

	// Once turn 1 is finalized via BindAssistantDelivery, turn 2 may reuse id="refund".
	rows, err := s.artifactSvc.ListDeliveries("wb-dup-check")
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected 1 committed delivery, got len=%d err=%v", len(rows), err)
	}
	if err := s.artifactSvc.BindAssistantDelivery("wb-dup-check", rows[0].ID, "entry-turn-1", "tc-1"); err != nil {
		t.Fatalf("BindAssistantDelivery: %v", err)
	}

	// Concurrent race in turn 2: exactly 1 succeeds and 1 fails with duplicate id.
	type res struct {
		txt   string
		isErr bool
	}
	ch := make(chan res, 2)
	for range 2 {
		go func() {
			txt, bad := call(t, client, "send_widget", map[string]any{
				"title": "Refund Next", "html": "<p>r-next</p>", "display": "inline", "id": "refund",
			})
			ch <- res{txt: txt, isErr: bad}
		}()
	}
	okCount, errCount := 0, 0
	for range 2 {
		r := <-ch
		if r.isErr {
			errCount++
		} else {
			okCount++
		}
	}
	if okCount != 1 || errCount != 1 {
		t.Fatalf("concurrent same-turn duplicate check: want 1 ok and 1 rejected, got ok=%d err=%d", okCount, errCount)
	}
}
