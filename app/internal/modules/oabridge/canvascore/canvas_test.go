package canvascore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCanvasScaffoldCheckAndExportSVG(t *testing.T) {
	tmp := t.TempDir()
	if IsCanvasFolder(tmp) {
		t.Fatalf("expected empty dir not to be detected as canvas")
	}
	if err := Scaffold(tmp, "核心架构评审画布"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	if !IsCanvasFolder(tmp) {
		t.Fatalf("expected IsCanvasFolder=true after Scaffold")
	}
	if got := ReadTitle(tmp); got != "核心架构评审画布" {
		t.Fatalf("ReadTitle = %q, want 核心架构评审画布", got)
	}

	docs := map[string]string{}
	metaRaw, err := os.ReadFile(filepath.Join(tmp, "db", "canvas", "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	docs["canvas/meta"] = string(metaRaw)
	entries, err := os.ReadDir(filepath.Join(tmp, "db", "elements"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		if strings.HasSuffix(ent.Name(), ".json") {
			b, rerr := os.ReadFile(filepath.Join(tmp, "db", "elements", ent.Name()))
			if rerr != nil {
				t.Fatal(rerr)
			}
			docs["elements/"+strings.TrimSuffix(ent.Name(), ".json")] = string(b)
		}
	}

	findings := Check(docs)
	for _, f := range findings {
		if f.Level == "error" {
			t.Fatalf("unexpected Check error: %+v", f)
		}
	}

	svgBytes, err := ExportSVG(docs)
	if err != nil {
		t.Fatalf("ExportSVG: %v", err)
	}
	svg := string(svgBytes)
	for _, token := range []string{`<svg`, `核心架构评审画布`, `需求输入与上下文`, `</svg>`} {
		if !strings.Contains(svg, token) {
			t.Fatalf("ExportSVG missing token %q", token)
		}
	}
}

func TestCanvasEditorHTMLZeroExternalCDNAndFourSkins(t *testing.T) {
	html := EditorHTML()
	if len(html) < 100_000 {
		t.Fatalf("expected rich embedded Velvet Canvas HTML bundle, got %d bytes", len(html))
	}
	for _, required := range []string{
		`<!doctype html>`,
		`lang="zh-CN"`,
		`data-al-skin=paper`,
		`data-al-skin=softdark`,
		`data-al-skin=dark`,
		`data-al-skin=glass`,
		`_api/db/get`,
		`_api/db/list`,
		`_api/db/write`,
		`_api/events`,
		`_api/comments`,
		`_api/share`,
		`_api/upload`,
		`lo-rail-mount`,
		`mountStudio`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("EditorHTML() missing required feature/token %q", required)
		}
	}

	// Ensure zero external CDN dependencies (only W3C XML/SVG/XHTML/MathML/XLink namespaces allowed).
	cleaned := html
	for _, w3c := range []string{
		"http://www.w3.org/2000/svg",
		"http://www.w3.org/1999/xhtml",
		"http://www.w3.org/1998/Math/MathML",
		"http://www.w3.org/1999/xlink",
		"http://www.w3.org/XML/1998/namespace",
	} {
		cleaned = strings.ReplaceAll(cleaned, w3c, "")
	}
	if strings.Contains(cleaned, "https://") || strings.Contains(cleaned, "http://") {
		t.Fatalf("EditorHTML() must contain zero external http(s) CDN URLs")
	}
}

func TestCanvasAgentLayoutBriefingTimelineAndLintFix(t *testing.T) {
	tmp := t.TempDir()
	if err := Scaffold(tmp, "Agent 绘图测试"); err != nil {
		t.Fatal(err)
	}

	layoutSpec := `{"title":"AI Flow","direction":"LR","nodes":[{"id":"a","label":"Prompt","color":"blue"},{"id":"b","label":"Lawrence","kind":"diamond","color":"violet"}],"edges":[{"from":"a","to":"b","label":"Wake"}]}`
	if _, err := ApplyLayout(tmp, []byte(layoutSpec), true); err != nil {
		t.Fatalf("ApplyLayout: %v", err)
	}
	sum, err := Summarize(tmp)
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if sum["totalShapes"].(int) < 3 {
		t.Fatalf("expected >=3 shapes after layout, got %+v", sum)
	}

	briefSpec := `{"title":"Parties","subtitle":"Case 01","cards":[{"id":"p1","row":0,"col":0,"eyebrow":"Claimant","title":"Alice","tone":"slate"},{"id":"p2","row":0,"col":1,"eyebrow":"Vendor","title":"Bob","tone":"teal"}],"edges":[{"from":"p1","to":"p2","label":"SPA"}]}`
	if _, err := ApplyBriefing(tmp, []byte(briefSpec), true); err != nil {
		t.Fatalf("ApplyBriefing: %v", err)
	}

	tlSpec := `{"title":"Timeline","events":[{"date":"4 Jan","title":"Signed","detail":"Agreement signed","tone":"teal","highlight":"amber"}]}`
	if _, err := ApplyTimeline(tmp, []byte(tlSpec), false); err != nil {
		t.Fatalf("ApplyTimeline: %v", err)
	}

	if _, err := LintAndFix(tmp, true); err != nil {
		t.Fatalf("LintAndFix: %v", err)
	}
}
