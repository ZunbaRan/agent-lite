package slidescore

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readProjectTextMap(t *testing.T, root string) (map[string]string, []string) {
	t.Helper()
	projDir := filepath.Join(root, "project")
	files := map[string]string{}
	var allPaths []string
	err := filepath.WalkDir(projDir, func(full string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(projDir, full)
		if rerr != nil {
			return rerr
		}
		slash := filepath.ToSlash(rel)
		raw, rerr := os.ReadFile(full)
		if rerr != nil {
			return rerr
		}
		files[slash] = string(raw)
		allPaths = append(allPaths, "project/"+slash)
		return nil
	})
	if err != nil {
		t.Fatalf("walk project: %v", err)
	}
	return files, allPaths
}

func countSlideErrors(findings []Finding) int {
	n := 0
	for _, f := range findings {
		if f.Level == "error" {
			n++
		}
	}
	return n
}

func TestScaffoldAndCheckAllDeckSchemas(t *testing.T) {
	dir := t.TempDir()
	if err := Scaffold(dir, "2026 年度产品技术发布会"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	if !IsSlidesFolder(dir) {
		t.Fatalf("expected IsSlidesFolder == true")
	}
	if got := ReadTitle(dir); got != "2026 年度产品技术发布会" {
		t.Fatalf("ReadTitle = %q", got)
	}

	files, allPaths := readProjectTextMap(t, dir)
	if len(files["slides/01-cover.html"]) == 0 || len(files["slides/02-overview.html"]) == 0 {
		t.Fatalf("expected 2 scaffolded widescreen slides")
	}
	if findings := Check(files, nil, allPaths); countSlideErrors(findings) != 0 {
		t.Fatalf("expected 0 errors on scaffolded deck, got %+v", findings)
	}

	// Also verify `project/` prefixed keys work identically
	prefixed := map[string]string{}
	for k, v := range files {
		prefixed["project/"+k] = v
	}
	if findings := Check(prefixed, nil, allPaths); countSlideErrors(findings) != 0 {
		t.Fatalf("expected 0 errors with project/-prefixed keys, got %+v", findings)
	}

	// Schema B: `slides` object array without `order`
	schemaB := map[string]string{
		"deck.json":        `{"title":"Demo","slides":[{"id":"intro","file":"slides/intro.html"}]}`,
		"slides/intro.html": `<section id="intro"><h1>你好</h1></section>`,
	}
	if findings := Check(schemaB, nil, nil); countSlideErrors(findings) != 0 {
		t.Fatalf("schemaB expected 0 errors, got %+v", findings)
	}

	// Schema C: `slides` map + `order`
	schemaC := map[string]string{
		"deck.json":      `{"title":"MapDeck","order":["s1"],"slides":{"s1":{"title":"第一页","file":"slides/s1.html"}}}`,
		"slides/s1.html": `<section id="s1"><h2>第一页</h2></section>`,
	}
	if findings := Check(schemaC, nil, nil); countSlideErrors(findings) != 0 {
		t.Fatalf("schemaC expected 0 errors, got %+v", findings)
	}

	// Missing slide file, empty slide file & missing /_blob/<id> must report errors
	broken := map[string]string{
		"deck.json":         `{"title":"Broken","order":["s1","s2"]}`,
		"slides/s1.html":    "   ",
	}
	if errs := countSlideErrors(Check(broken, nil, nil)); errs < 2 {
		t.Fatalf("expected >= 2 errors for empty s1 and missing s2, got %d", errs)
	}

	blobID := "0123456789abcdef0123456789abcdef"
	withBlob := map[string]string{
		"deck.json":      `{"title":"BlobDeck","order":["s1"]}`,
		"slides/s1.html": `<section><img src="/_blob/` + blobID + `"></section>`,
	}
	if countSlideErrors(Check(withBlob, nil, nil)) == 0 {
		t.Fatalf("expected error when blobID missing")
	}
	if countSlideErrors(Check(withBlob, []string{blobID}, nil)) != 0 {
		t.Fatalf("expected 0 errors when blobID present")
	}
}

func makeSamplePNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 120, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 120; x++ {
			img.Set(x, y, color.RGBA{R: 41, G: 82, B: 179, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func assertWellFormedXML(t *testing.T, name string, raw []byte) {
	t.Helper()
	dec := xml.NewDecoder(bytes.NewReader(raw))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatalf("XML syntax error in %s: %v\nContent:\n%s", name, err, string(raw))
		}
	}
}

func TestExportPPTXValidOOXMLStructureAndMedia(t *testing.T) {
	dir := t.TempDir()
	if err := Scaffold(dir, "架构升级汇报"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}

	// Write a real `/_blob/<32-hex>.png` image and a rich 3rd slide with dark bg, table, list, and image
	blobID := "fedcba9876543210fedcba9876543210"
	blobDir := filepath.Join(dir, "_blobs")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pngData := makeSamplePNG(t)
	if err := os.WriteFile(filepath.Join(blobDir, blobID+".png"), pngData, 0o644); err != nil {
		t.Fatal(err)
	}

	slide3HTML := `<section id="03-detail" class="slide" style="background:#1B2234;color:#F2F4F8;">
  <h2>核心性能对比与架构图</h2>
  <p>纯 Go 自研引擎全面替代旧版重型前端包。</p>
  <ul>
    <li>零 CGO 跨平台静态编译</li>
    <li>原生 16:9 宽屏 PowerPoint 直出</li>
  </ul>
  <table>
    <thead><tr><th>模块</th><th>体积</th></tr></thead>
    <tbody><tr><td>演示工坊</td><td>92 KB</td></tr></tbody>
  </table>
  <img src="/_blob/` + blobID + `" alt="架构示意图" width="320">
  <aside>内部私密演讲提示词不应渲染在幻灯片画布上</aside>
</section>`
	if err := os.WriteFile(filepath.Join(dir, "project", "slides", "03-detail.html"), []byte(slide3HTML), 0o644); err != nil {
		t.Fatal(err)
	}
	deckJSON := `{"v":5,"title":"架构升级汇报","order":["01-cover","02-overview","03-detail"]}`
	if err := os.WriteFile(filepath.Join(dir, "project", "deck.json"), []byte(deckJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	fileName, pptxBytes, err := ExportPPTX(dir)
	if err != nil {
		t.Fatalf("ExportPPTX: %v", err)
	}
	if fileName != "架构升级汇报.pptx" {
		t.Fatalf("unexpected fileName = %q", fileName)
	}
	if len(pptxBytes) < 2048 {
		t.Fatalf("expected non-trivial .pptx archive, got %d bytes", len(pptxBytes))
	}

	zr, err := zip.NewReader(bytes.NewReader(pptxBytes), int64(len(pptxBytes)))
	if err != nil {
		t.Fatalf("open pptx zip: %v", err)
	}

	entries := map[string][]byte{}
	for _, f := range zr.File {
		rc, oerr := f.Open()
		if oerr != nil {
			t.Fatalf("open entry %s: %v", f.Name, oerr)
		}
		b, rerr := io.ReadAll(rc)
		_ = rc.Close()
		if rerr != nil {
			t.Fatalf("read entry %s: %v", f.Name, rerr)
		}
		entries[f.Name] = b
		if strings.HasSuffix(f.Name, ".xml") || strings.HasSuffix(f.Name, ".rels") {
			assertWellFormedXML(t, f.Name, b)
		}
	}

	requiredEntries := []string{
		"[Content_Types].xml",
		"_rels/.rels",
		"docProps/core.xml",
		"docProps/app.xml",
		"ppt/presentation.xml",
		"ppt/_rels/presentation.xml.rels",
		"ppt/presProps.xml",
		"ppt/viewProps.xml",
		"ppt/tableStyles.xml",
		"ppt/theme/theme1.xml",
		"ppt/slideMasters/slideMaster1.xml",
		"ppt/slideMasters/_rels/slideMaster1.xml.rels",
		"ppt/slideLayouts/slideLayout1.xml",
		"ppt/slideLayouts/_rels/slideLayout1.xml.rels",
		"ppt/slides/slide1.xml",
		"ppt/slides/slide2.xml",
		"ppt/slides/slide3.xml",
		"ppt/slides/_rels/slide3.xml.rels",
		"ppt/media/image1.png",
	}
	for _, req := range requiredEntries {
		if _, ok := entries[req]; !ok {
			t.Fatalf("exported .pptx missing required OOXML entry %q", req)
		}
	}

	presXML := string(entries["ppt/presentation.xml"])
	if !strings.Contains(presXML, `cx="12192000" cy="6858000"`) {
		t.Fatalf("expected 16:9 widescreen EMU dimensions in presentation.xml, got:\n%s", presXML)
	}

	slide3XML := string(entries["ppt/slides/slide3.xml"])
	for _, want := range []string{
		`<a:srgbClr val="1B2234"/>`,
		"核心性能对比与架构图",
		"零 CGO 跨平台静态编译",
		`<a:tbl>`,
		"演示工坊",
		`<p:pic>`,
		`<a:blip r:embed="rIdImg1"/>`,
	} {
		if !strings.Contains(slide3XML, want) {
			t.Fatalf("slide3.xml missing expected OOXML fragment %q:\n%s", want, slide3XML)
		}
	}
	if strings.Contains(slide3XML, "内部私密演讲提示词") {
		t.Fatalf("speaker notes <aside> must not render onto slide3 visual shapes")
	}
	if !bytes.Equal(entries["ppt/media/image1.png"], pngData) {
		t.Fatalf("ppt/media/image1.png bytes mismatch")
	}
}

func TestEditorHTML(t *testing.T) {
	html := EditorHTML()
	if len(html) < 25000 {
		t.Fatalf("expected rich self-owned slides_ui/index.html, got %d bytes", len(html))
	}
	for _, want := range []string{
		"1920",
		"1080",
		"ResizeObserver",
		"data-slide-id",
		"+ 新建幻灯片",
		"复制本页",
		"删除本页",
		"全屏放映",
		"_api/slides/export?format=pptx",
		"@page",
		"历史版本",
		"局域网共享",
		"_api/comments",
		"_api/events",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("slides_ui/index.html missing %q", want)
		}
	}
	if strings.Contains(html, "https://cdn.") || strings.Contains(html, "unpkg.com") || strings.Contains(html, "jsdelivr.net") {
		t.Fatalf("slides_ui/index.html must have zero external CDN dependencies")
	}
}
