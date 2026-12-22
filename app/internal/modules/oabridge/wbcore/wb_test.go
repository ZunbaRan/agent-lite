package wbcore

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func countErrors(findings []Finding) int {
	n := 0
	for _, f := range findings {
		if f.Level == "error" {
			n++
		}
	}
	return n
}

func assertWellFormedXML(t *testing.T, raw []byte) {
	t.Helper()
	dec := xml.NewDecoder(bytes.NewReader(raw))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatalf("invalid XML in SVG output: %v\nSVG:\n%s", err, string(raw))
		}
	}
}

func TestScaffoldAndFolderHelpers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "arch-board")
	if IsWhiteboardFolder(dir) {
		t.Fatalf("expected empty dir not to be detected as whiteboard")
	}

	if err := Scaffold(dir, "微服务网关架构推演"); err != nil {
		t.Fatalf("Scaffold failed: %v", err)
	}
	if !IsWhiteboardFolder(dir) {
		t.Fatalf("expected IsWhiteboardFolder(dir) == true after Scaffold")
	}
	if got := ReadTitle(dir); got != "微服务网关架构推演" {
		t.Fatalf("ReadTitle = %q, want %q", got, "微服务网关架构推演")
	}

	// Verify db/board/meta.json + 3 starter nodes + 2 connected arrows exist on disk.
	metaBytes, err := os.ReadFile(filepath.Join(dir, "db", "board", "meta.json"))
	if err != nil {
		t.Fatalf("read meta.json: %v", err)
	}
	var meta struct {
		V     int      `json:"v"`
		Title string   `json:"title"`
		Order []string `json:"order"`
	}
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		t.Fatalf("unmarshal meta.json: %v", err)
	}
	if meta.V != 1 || meta.Title != "微服务网关架构推演" || len(meta.Order) != 5 {
		t.Fatalf("unexpected meta.json: %+v", meta)
	}

	docs := map[string]string{
		"board/meta": string(metaBytes),
	}
	elemEntries, err := os.ReadDir(filepath.Join(dir, "db", "elements"))
	if err != nil {
		t.Fatalf("ReadDir elements: %v", err)
	}
	nodeCount, arrowCount := 0, 0
	for _, ent := range elemEntries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(dir, "db", "elements", ent.Name()))
		if rerr != nil {
			t.Fatalf("read %s: %v", ent.Name(), rerr)
		}
		id := strings.TrimSuffix(ent.Name(), ".json")
		docs["elements/"+id] = string(raw)
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("unmarshal %s: %v", ent.Name(), err)
		}
		if obj["type"] == "arrow" {
			arrowCount++
		} else {
			nodeCount++
		}
	}
	if nodeCount != 3 || arrowCount != 2 {
		t.Fatalf("expected 3 starter nodes and 2 arrows, got nodes=%d arrows=%d", nodeCount, arrowCount)
	}

	findings := Check(docs)
	if errs := countErrors(findings); errs != 0 {
		t.Fatalf("Check(scaffold) expected 0 errors, got %d: %+v", errs, findings)
	}

	svgBytes, err := ExportSVGFromRoot(dir)
	if err != nil {
		t.Fatalf("ExportSVGFromRoot: %v", err)
	}
	assertWellFormedXML(t, svgBytes)
	svgStr := string(svgBytes)
	for _, want := range []string{
		`<svg `,
		`id="node-n1"`,
		`data-node-id="n1"`,
		`id="node-a1"`,
		`data-node-id="a2"`,
		`微服务网关架构推演`,
		`解析意图`,
		`实时产出`,
	} {
		if !strings.Contains(svgStr, want) {
			t.Fatalf("exported SVG missing %q", want)
		}
	}
}

func TestCheckAllRecognizedElementTypesAndVariants(t *testing.T) {
	docs := map[string]string{
		"board/meta":        `{"v":1,"title":"全类型校验","order":["e1","e2","e3","e4","e5","e6","e7","e8","e9","e10","e11","e12","e13","e14","e15","e16","e17","e18","e19","e20","e21"]}`,
		"board/inks":        `{"colors":{}}`,
		"elements/e1":       `{"type":"shape","kind":"rect","x":10,"y":20,"w":180,"h":80,"text":"Shape Rect"}`,
		"elements/e2":       `{"type":"rect","x":10,"y":120,"w":180,"h":80,"text":"Shorthand Rect"}`,
		"elements/e3":       `{"type":"rectangle","x":220,"y":20,"width":200,"height":90,"fill":"blue"}`,
		"elements/e4":       `{"type":"rounded","x":220,"y":130,"w":180,"h":80}`,
		"elements/e5":       `{"type":"ellipse","x":440,"y":20,"w":160,"h":90}`,
		"elements/e6":       `{"type":"circle","x":440,"y":130,"w":100,"h":100}`,
		"elements/e7":       `{"type":"diamond","x":620,"y":20,"w":160,"h":100}`,
		"elements/e8":       `{"type":"note","x":10,"y":260,"w":200,"h":150,"text":"黄色便签","color":"yellow"}`,
		"elements/e9":       `{"type":"sticky","x":230,"y":260,"w":200,"h":150,"text":"Sticky 变体"}`,
		"elements/e10":      `{"type":"container","x":0,"y":0,"w":900,"h":500,"text":"核心域容器"}`,
		"elements/e11":      `{"type":"frame","x":0,"y":520,"w":500,"h":300,"label":"Frame 变体"}`,
		"elements/e12":      `{"type":"group","x":520,"y":520,"w":380,"h":300}`,
		"elements/e13":      `{"type":"text","x":50,"y":440,"text":"架构总览标题","size":"xl"}`,
		"elements/e14":      `{"type":"arrow","from":"e1","to":"e3","label":"RPC"}`,
		"elements/e15":      `{"type":"line","from":[10,10],"to":[200,40]}`,
		"elements/e16":      `{"type":"edge","start":{"id":"e3","side":"E"},"end":{"id":"e5","side":"W"}}`,
		"elements/e17":      `{"type":"connector","from":{"x":20,"y":30},"to":{"x":180,"y":90}}`,
		"elements/e18":      `{"type":"image","x":660,"y":260,"w":240,"h":160,"src":"/_blob/0123456789abcdef0123456789abcdef"}`,
		"elements/e19":      `{"type":"stroke","points":[[10,20],[30,45],[60,40]],"color":"terracotta"}`,
		"elements/e20":      `{"type":"freedraw","points":[{"x":100,"y":120},{"x":140,"y":155}]}`,
		"db/elements/e21.json": `{"type":"path","d":"M 10 10 Q 40 20 80 10"}`,
		"elements/e22":      `{"shape":"cylinder","x":660,"y":440,"w":160,"h":100,"text":"PostgreSQL"}`,
	}

	findings := Check(docs)
	if errs := countErrors(findings); errs != 0 {
		t.Fatalf("expected 0 errors across all 22 element variants, got %d: %+v", errs, findings)
	}
}

func TestCheckInvalidBoards(t *testing.T) {
	cases := []struct {
		name string
		docs map[string]string
	}{
		{
			name: "missing board/meta",
			docs: map[string]string{
				"elements/n1": `{"type":"rect","x":0,"y":0,"w":100,"h":60}`,
			},
		},
		{
			name: "malformed board/meta json",
			docs: map[string]string{
				"board/meta": `{bad json`,
			},
		},
		{
			name: "non-array order in meta",
			docs: map[string]string{
				"board/meta": `{"v":1,"title":"Bad","order":"n1"}`,
			},
		},
		{
			name: "empty element object",
			docs: map[string]string{
				"board/meta":  `{"v":1,"title":"Empty El"}`,
				"elements/n1": `{}`,
			},
		},
		{
			name: "malformed element json",
			docs: map[string]string{
				"board/meta":  `{"v":1,"title":"Broken JSON"}`,
				"elements/n1": `["array-not-object"]`,
			},
		},
		{
			name: "unrecognized element type",
			docs: map[string]string{
				"board/meta":  `{"v":1,"title":"Unknown Type"}`,
				"elements/n1": `{"type":"unknown_xyz_widget","x":10,"y":20}`,
			},
		},
		{
			name: "image without src",
			docs: map[string]string{
				"board/meta":   `{"v":1,"title":"Broken Image"}`,
				"elements/img": `{"type":"image","x":10,"y":20,"w":200,"h":120}`,
			},
		},
		{
			name: "stroke without points or path",
			docs: map[string]string{
				"board/meta":  `{"v":1,"title":"Empty Stroke"}`,
				"elements/s1": `{"type":"stroke","points":[]}`,
			},
		},
		{
			name: "arrow without endpoints",
			docs: map[string]string{
				"board/meta":  `{"v":1,"title":"Broken Arrow"}`,
				"elements/a1": `{"type":"arrow","label":"orphan"}`,
			},
		},
		{
			name: "negative width on shape",
			docs: map[string]string{
				"board/meta":  `{"v":1,"title":"Negative Width"}`,
				"elements/n1": `{"type":"rect","x":10,"y":10,"w":-50,"h":80}`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := Check(tc.docs)
			if countErrors(findings) == 0 {
				t.Fatalf("case %q expected at least 1 error finding, got %+v", tc.name, findings)
			}
		})
	}
}

func TestExportSVGRendersAllShapesArrowsAndStrokes(t *testing.T) {
	docs := map[string]string{
		"board/meta": `{"v":1,"title":"高可用网关架构 & 流量调度","order":["c1","n1","n2","n3","db1","note1","txt1","img1","s1","a1","a2"]}`,
		"elements/c1": `{"type":"container","x":40,"y":60,"w":920,"h":420,"text":"核心接入与路由集群","color":"white"}`,
		"elements/n1": `{"type":"shape","kind":"rounded","x":80,"y":150,"w":210,"h":88,"text":"边缘网关 Gateway\nSLA < 25ms & \"P99\"","color":"blue"}`,
		"elements/n2": `{"type":"diamond","x":370,"y":144,"w":180,"h":100,"text":"鉴权通过?","color":"peach"}`,
		"elements/n3": `{"type":"ellipse","x":640,"y":150,"w":200,"h":88,"text":"工作流编排器","color":"green"}`,
		"elements/db1": `{"type":"cylinder","x":650,"y":310,"w":180,"h":96,"text":"状态存储集群","color":"purple"}`,
		"elements/note1": `{"type":"note","x":90,"y":290,"w":220,"h":140,"text":"评审纪要\n1. 支持双活容灾\n2. 压测峰值 50k QPS","color":"yellow","tilt":-2}`,
		"elements/txt1": `{"type":"text","x":40,"y":14,"text":"系统总体拓扑图 v2.0","size":"xl","color":"ink"}`,
		"elements/img1": `{"type":"image","x":1000,"y":120,"w":240,"h":160,"src":"/_blob/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
		"elements/s1": `{"type":"stroke","points":[[360,320],[395,305],[430,330],[470,315]],"color":"terracotta","strokeWidth":3.5}`,
		"elements/a1": `{"type":"arrow","from":"n1","to":"n2","fromSide":"E","toSide":"W","route":"curved","head":"end","label":"HTTPS / mTLS"}`,
		"elements/a2": `{"type":"arrow","from":"n2","to":"db1","fromSide":"S","toSide":"W","route":"orthogonal","head":"both","dash":true,"color":"purple","label":"读写状态 & 审计"}`,
	}

	rawSVG, err := ExportSVG(docs)
	if err != nil {
		t.Fatalf("ExportSVG failed: %v", err)
	}
	assertWellFormedXML(t, rawSVG)

	s := string(rawSVG)
	for _, token := range []string{
		`<?xml version="1.0" encoding="UTF-8"?>`,
		`viewBox="`,
		`id="node-c1"`,
		`data-node-id="n1"`,
		`data-node-id="db1"`,
		`&lt; 25ms &amp; &#34;P99&#34;`,
		`HTTPS / mTLS`,
		`读写状态 &amp; 审计`,
		`stroke-dasharray="7 5"`,
		`<polygon `,
		`<ellipse `,
		`<image href="/_blob/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`,
		` Q `,
		` C `,
	} {
		if !strings.Contains(s, token) {
			t.Fatalf("ExportSVG output missing expected token %q", token)
		}
	}
}

func TestEditorHTMLSelfOwnedChineseAndFourSkins(t *testing.T) {
	html := EditorHTML()
	if len(html) < 50_000 {
		t.Fatalf("expected rich EditorHTML bundle, got %d bytes", len(html))
	}
	for _, required := range []string{
		`<!doctype html>`,
		`lang="zh-CN"`,
		`data-al-skin="paper"`,
		`data-al-skin="softdark"`,
		`data-al-skin="dark"`,
		`data-al-skin="glass"`,
		`data-node-id=`,
		`id="node-`,
		`_api/db/get`,
		`_api/db/list`,
		`_api/db/write`,
		`_api/events`,
		`_api/comments`,
		`_api/share`,
		`_api/upload`,
		`导出矢量图`,
		`导出高清图片`,
		`共享`,
		`lo-rail-mount`,
		`LoComments.mountStudio`,
		`适应画布`,
		`连线箭头`,
		`手绘笔`,
		`便签贴`,
		`分组容器`,
	} {
		if !strings.Contains(html, required) {
			t.Fatalf("EditorHTML() missing required feature/token %q", required)
		}
	}

	// Ensure zero external CDN dependencies (only W3C XML/SVG namespace URI is allowed).
	cleaned := strings.ReplaceAll(html, "http://www.w3.org/2000/svg", "")
	if strings.Contains(cleaned, "https://") || strings.Contains(cleaned, "http://") {
		t.Fatalf("EditorHTML() must contain zero external http(s) CDN URLs")
	}
}
