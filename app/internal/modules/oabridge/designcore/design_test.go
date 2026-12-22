package designcore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScaffoldAndStandardHTMLCheck(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "saas-prototype")

	if err := Scaffold(root, "云原生协同控制台原型"); err != nil {
		t.Fatalf("Scaffold failed: %v", err)
	}

	canvasPath := filepath.Join(root, "project", "canvas.json")
	mainPath := filepath.Join(root, "project", "Main.html")
	mobilePath := filepath.Join(root, "project", "Mobile.html")

	for _, p := range []string{canvasPath, mainPath, mobilePath} {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() || st.Size() == 0 {
			t.Fatalf("expected non-empty scaffolded file %s, err=%v", p, err)
		}
	}

	canvasRaw, err := os.ReadFile(canvasPath)
	if err != nil {
		t.Fatalf("read canvas.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(canvasRaw, &doc); err != nil {
		t.Fatalf("unmarshal canvas.json: %v", err)
	}
	if doc["title"] != "云原生协同控制台原型" {
		t.Fatalf("canvas.json title = %v, want 云原生协同控制台原型", doc["title"])
	}
	boards, ok := doc["boards"].(map[string]any)
	if !ok || len(boards) < 2 {
		t.Fatalf("expected at least 2 starter boards in canvas.json, got %#v", doc["boards"])
	}

	mainRaw, _ := os.ReadFile(mainPath)
	mobileRaw, _ := os.ReadFile(mobilePath)
	if strings.Contains(strings.ToLower(string(mainRaw)), "<x-dc") {
		t.Fatalf("starter Main.html should be pure standard HTML5 without <x-dc>")
	}

	// Keyed relative to `project/` just like `oabridge.ProjectStore.ReadTextFiles()`.
	relFiles := map[string]string{
		"canvas.json": string(canvasRaw),
		"Main.html":   string(mainRaw),
		"Mobile.html": string(mobileRaw),
	}
	allPaths := []string{"project/canvas.json", "project/Main.html", "project/Mobile.html"}
	if findings := Check(relFiles, nil, allPaths); len(findings) != 0 {
		t.Fatalf("expected 0 findings on scaffolded standard HTML5 project, got %+v", findings)
	}

	// Keyed with `project/` prefix must also pass identically.
	prefixedFiles := map[string]string{
		"project/canvas.json": string(canvasRaw),
		"project/Main.html":   string(mainRaw),
		"project/Mobile.html": string(mobileRaw),
	}
	if findings := Check(prefixedFiles, nil, allPaths); len(findings) != 0 {
		t.Fatalf("expected 0 findings with project/-prefixed keys, got %+v", findings)
	}

	// Idempotency: re-running Scaffold must not overwrite customized Main.html.
	customHTML := "<!doctype html><html><body><h1>自定义改稿内容</h1></body></html>"
	if err := os.WriteFile(mainPath, []byte(customHTML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Scaffold(root, "另一个标题"); err != nil {
		t.Fatalf("second Scaffold failed: %v", err)
	}
	afterMain, _ := os.ReadFile(mainPath)
	if string(afterMain) != customHTML {
		t.Fatalf("Scaffold overwrote existing Main.html")
	}
}

func TestCheckStandardAndLegacyXDCHandling(t *testing.T) {
	// 1. Standard HTML saved under legacy `.dc.html` filename WITHOUT `<x-dc>` must pass with 0 findings.
	filesStdDC := map[string]string{
		"canvas.json":  `{"v":3,"title":"Std","boards":{"Main.dc.html":{"x":0,"y":0,"w":1280,"h":800}},"order":["Main.dc.html"]}`,
		"Main.dc.html": `<!doctype html><html lang="zh-CN"><body><main><button class="primary-btn">立即结账</button></main></body></html>`,
	}
	if findings := Check(filesStdDC, nil, nil); len(findings) != 0 {
		t.Fatalf("standard HTML inside .dc.html should pass with 0 findings, got %+v", findings)
	}

	// 2. Legacy `<x-dc>` + `<helmet>` + `DCLogic` (both `class Component` and `class C`) must pass with 0 findings.
	legacyBoardA := `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <script src="./support.js"></script>
</head>
<body>
<x-dc>
<helmet><style>body { margin: 0; }</style></helmet>
<div><h1>{{headline}}</h1></div>
</x-dc>
<script type="text/x-dc" data-dc-script data-props='{"headline":{"editor":"text","default":"Checkout"}}'>
class Component extends DCLogic {
  renderVals() { return { headline: this.props.headline ?? 'Checkout' }; }
}
</script>
</body>
</html>`
	legacyBoardB := `<!doctype html><html><head><script src="./support.js"></script></head><body><!-- <x-dc> in comment ignored --><x-dc><div>Hello Collab</div></x-dc><script type="text/x-dc" data-dc-script>class C extends DCLogic{renderVals(){return {};}}</script></body></html>`

	filesLegacy := map[string]string{
		"canvas.json": `{"v":3,"title":"Legacy","boards":{"A.dc.html":{"x":0,"y":0,"w":1280,"h":800},"B.dc.html":{"x":1360,"y":0,"w":620,"h":460}},"order":["A.dc.html","B.dc.html"]}`,
		"A.dc.html":   legacyBoardA,
		"B.dc.html":   legacyBoardB,
	}
	if findings := Check(filesLegacy, nil, nil); len(findings) != 0 {
		t.Fatalf("valid legacy <x-dc> boards should pass with 0 findings, got %+v", findings)
	}

	// 3. Broken/unclosed `<x-dc>` tag must report an error finding.
	filesUnclosedXDC := map[string]string{
		"canvas.json":    `{"v":3,"title":"Broken","boards":{"Broken.dc.html":{"x":0,"y":0,"w":800,"h":600}}}`,
		"Broken.dc.html": "<!doctype html>\n<html><body>\n<x-dc>\n<div>缺少闭合标签</div>\n</body></html>",
	}
	fUnclosed := Check(filesUnclosedXDC, nil, nil)
	if len(fUnclosed) == 0 || fUnclosed[0].Level != "error" || fUnclosed[0].File != "project/Broken.dc.html" {
		t.Fatalf("expected error finding on unclosed <x-dc>, got %+v", fUnclosed)
	}

	// 4. Invalid `data-props` JSON or missing `DCLogic` in `data-dc-script` must report findings.
	filesBadScript := map[string]string{
		"canvas.json": `{"v":3,"title":"BadScript","boards":{"Bad.dc.html":{"x":0,"y":0,"w":800,"h":600}}}`,
		"Bad.dc.html": `<!doctype html><html><body><x-dc><div>Hi</div></x-dc><script type="text/x-dc" data-dc-script data-props='{not-json}'>const nope = 1;</script></body></html>`,
	}
	fBadScript := Check(filesBadScript, nil, nil)
	if len(fBadScript) < 2 {
		t.Fatalf("expected findings for invalid data-props JSON and missing DCLogic, got %+v", fBadScript)
	}
}

func TestCheckMissingFilesArraySchemaAndBlobRefs(t *testing.T) {
	// Missing canvas.json
	if findings := Check(map[string]string{}, nil, nil); len(findings) == 0 || findings[0].File != "project/canvas.json" {
		t.Fatalf("expected missing canvas.json error, got %+v", findings)
	}

	// Missing referenced board file + empty board file
	filesMissing := map[string]string{
		"canvas.json": `{"v":3,"title":"Demo","boards":[{"id":"b1","file":"Home.html","w":1440,"h":900},{"id":"b2","path":"Empty.html","w":390,"h":844}]}`,
		"Empty.html":  "   \n\t  ",
	}
	fMissing := Check(filesMissing, nil, nil)
	if len(fMissing) != 2 {
		t.Fatalf("expected 2 findings (missing Home.html + empty Empty.html), got %+v", fMissing)
	}

	// Valid vs broken `/_blob/<32-hex>` references in HTML & CSS
	validBlob := "0123456789abcdef0123456789abcdef"
	missingBlob := "deadbeefdeadbeefdeadbeefdeadbeef"
	filesBlobs := map[string]string{
		"canvas.json": `{"v":3,"title":"Blobs","boards":{"Main.html":{"x":0,"y":0,"w":1280,"h":800}}}`,
		"Main.html":   `<!doctype html><html><body><img src="/_blob/` + validBlob + `" /><img src="/_blob/` + missingBlob + `" /></body></html>`,
		"theme.css":   `.hero { background-image: url("/_blob/bad-non-hex-id"); }`,
	}
	fBlobs := Check(filesBlobs, []string{validBlob}, nil)
	if len(fBlobs) != 2 {
		t.Fatalf("expected 2 broken blob findings (missing 32-hex + bad-non-hex-id), got %+v", fBlobs)
	}
	for _, f := range fBlobs {
		if f.Level != "error" || strings.Contains(f.Message, validBlob) {
			t.Fatalf("unexpected blob finding: %+v", f)
		}
	}
}

func TestSupportJSAndEditorHTML(t *testing.T) {
	js := SupportJS()
	if len(js) < 500 || len(js) > 16384 {
		t.Fatalf("unexpected SupportJS byte length: %d", len(js))
	}
	jsText := string(js)
	for _, token := range []string{
		"window.DCLogic",
		"setState",
		"renderVals",
		"helmet",
		"sc-if",
		"sc-for",
		"inspectAt",
		"__alDesign",
	} {
		if !strings.Contains(jsText, token) {
			t.Fatalf("SupportJS missing expected token %q", token)
		}
	}

	// Defensive copy check
	js[0] = 'X'
	if SupportJS()[0] == 'X' {
		t.Fatalf("SupportJS() must return a fresh copy so callers cannot mutate embedded bytes")
	}

	html := EditorHTML()
	if len(html) < 50*1024 || len(html) > 150*1024 {
		t.Fatalf("unexpected EditorHTML size: %d bytes", len(html))
	}
	if strings.Contains(html, "https://cdn.") || strings.Contains(html, "https://unpkg.com") {
		t.Fatalf("EditorHTML must have zero external CDN dependencies")
	}
	if strings.Contains(html, "apiPost=(u,b)=>apiPost") || !strings.Contains(html, "const apiPost=(u,b)=>apiJson(") {
		t.Fatalf("EditorHTML apiPost helper must delegate to apiJson without self-recursion")
	}
	for _, want := range []string{
		`lang="zh-CN"`,
		"点选元素",
		"红笔圈画",
		"交互试玩",
		"全屏试玩",
		"新建画板",
		"源码编辑",
		"历史版本",
		"评论",
		"LoComments.mountStudio(",
		`id="lo-rail-mount"`,
		"共享",
		"导出当前选中画板",
		"@Agent",
		"全部适应",
		"translate3d(",
		"elementFromPoint",
		"dataset.boardId",
		"dataset.boardPath",
		`data-al-skin="softdark"`,
		"_api/comments/create",
		"_api/publish",
		"_api/history",
		"_api/events",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("EditorHTML missing required Studio UI token %q", want)
		}
	}
}
