package slidescore

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// MarkerRelPath identifies a Slides Studio artifact folder.
const MarkerRelPath = "project/deck.json"

//go:embed slides_ui/index.html
var embeddedEditorHTML string

// EditorHTML returns the self-owned Chinese 4-skin 1920x1080 Slides Studio web editor HTML.
func EditorHTML() string {
	return composedEditorHTML
}

// Finding represents one project validation error, warning, or info item.
type Finding struct {
	File    string `json:"file"`
	Level   string `json:"level"` // "error" | "warning" | "info"
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

// SlideEntry represents one resolved slide entry from `project/deck.json`.
type SlideEntry struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
	File  string `json:"file"` // Relative to `project/`, e.g. `slides/01-cover.html`
}

// IsSlidesFolder reports whether absRoot contains `project/deck.json`.
func IsSlidesFolder(absRoot string) bool {
	if strings.TrimSpace(absRoot) == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(absRoot, filepath.FromSlash(MarkerRelPath)))
	return err == nil && !st.IsDir()
}

// ReadTitle reads the human-readable title from `project/deck.json`.
func ReadTitle(absRoot string) string {
	raw, err := os.ReadFile(filepath.Join(absRoot, filepath.FromSlash(MarkerRelPath)))
	if err == nil {
		var meta struct {
			Title string `json:"title"`
			Name  string `json:"name"`
		}
		if json.Unmarshal(raw, &meta) == nil {
			if strings.TrimSpace(meta.Title) != "" {
				return strings.TrimSpace(meta.Title)
			}
			if strings.TrimSpace(meta.Name) != "" {
				return strings.TrimSpace(meta.Name)
			}
		}
	}
	base := filepath.Base(absRoot)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "演示文稿"
	}
	return base
}

var blobRefRe = regexp.MustCompile(`/_blob/([0-9a-zA-Z_-]+)`)

func writeFileAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".slides-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, dst)
}

// Scaffold initializes a new `slides` project directory with:
// - `project/deck.json`
// - `project/deck.css`
// - `project/slides/01-cover.html` (1920x1080 Chinese widescreen cover slide)
// - `project/slides/02-overview.html` (1920x1080 Chinese widescreen KPI & overview slide).
func Scaffold(absRoot, title string) error {
	if strings.TrimSpace(absRoot) == "" {
		return errors.New("absRoot is required")
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "季度战略与核心成果汇报"
	}

	deckDoc := map[string]any{
		"v":     5,
		"title": title,
		"lists": "css",
		"format": map[string]any{
			"v":      1,
			"shared": []string{"project/deck.css"},
		},
		"cover": "01-cover",
		"order": []string{"01-cover", "02-overview"},
		"slides": []map[string]any{
			{
				"id":    "01-cover",
				"title": "封面 · " + title,
				"file":  "slides/01-cover.html",
			},
			{
				"id":    "02-overview",
				"title": "核心概览与关键业务指标",
				"file":  "slides/02-overview.html",
			},
		},
	}
	deckBytes, err := json.MarshalIndent(deckDoc, "", "  ")
	if err != nil {
		return err
	}

	deckCSS := `:root {
  --slide-bg: #F7F8FC;
  --slide-surface: #FFFFFF;
  --slide-ink: #17191F;
  --slide-muted: #525866;
  --slide-line: #DCE0EC;
  --slide-accent: #2952B3;
  --slide-accent-soft: #E9EFFC;
  --slide-pass: #136C38;
}

section.slide {
  width: 1920px;
  height: 1080px;
  box-sizing: border-box;
  padding: 96px 120px;
  background: var(--slide-bg);
  color: var(--slide-ink);
  font-family: "Inter", -apple-system, BlinkMacSystemFont, "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", sans-serif;
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  position: relative;
  overflow: hidden;
}

section.slide-cover {
  background: #141824;
  color: #F4F6FB;
  justify-content: center;
  gap: 32px;
}

.eyebrow {
  display: inline-block;
  padding: 8px 18px;
  border-radius: 999px;
  font-size: 20px;
  font-weight: 600;
  letter-spacing: 0.04em;
  background: rgba(142, 176, 245, 0.16);
  color: #9BB8F8;
  width: fit-content;
}

.cover-title {
  margin: 0;
  font-size: 84px;
  line-height: 1.16;
  font-weight: 750;
  letter-spacing: -0.02em;
  max-width: 1460px;
}

.cover-sub {
  margin: 0;
  font-size: 32px;
  line-height: 1.5;
  color: #B2B9CC;
  max-width: 1260px;
}

.slide-header h2 {
  margin: 12px 0 0;
  font-size: 56px;
  line-height: 1.2;
  font-weight: 700;
}

.kpi-row {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 36px;
  margin-top: 28px;
}

.kpi-card {
  background: #FFFFFF;
  border: 1px solid #DCE0EC;
  border-radius: 20px;
  padding: 40px 44px;
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.kpi-num {
  font-size: 68px;
  font-weight: 750;
  color: #2952B3;
  font-variant-numeric: tabular-nums;
  line-height: 1.1;
}

.kpi-label {
  font-size: 24px;
  font-weight: 600;
  color: #17191F;
}

.kpi-desc {
  font-size: 20px;
  line-height: 1.5;
  color: #525866;
}

section.slide aside {
  display: none;
}
`

	coverHTML := fmt.Sprintf(`<section id="01-cover" class="slide slide-cover" style="background:#141824;color:#F4F6FB;">
  <div class="eyebrow">2026 年度经营与产品战略简报</div>
  <h1 class="cover-title">%s</h1>
  <p class="cover-sub">聚焦核心客户留存、确定性交付质量与全链路协同效率提升</p>
  <div style="margin-top:44px;padding-top:28px;border-top:1px solid rgba(255,255,255,0.14);display:flex;gap:48px;font-size:22px;color:#9CA5BC;">
    <div>汇报团队：产品与研发中心</div>
    <div>画幅标准：1920 × 1080 (16:9 Widescreen)</div>
  </div>
  <aside>开场介绍本次汇报的三大核心议题：业务增长数据、关键架构突破以及下一阶段里程碑计划。</aside>
</section>
`, escapeHTMLText(title))

	overviewHTML := `<section id="02-overview" class="slide" style="background:#F7F8FC;color:#17191F;">
  <div class="slide-header">
    <div style="font-size:20px;font-weight:700;color:#2952B3;letter-spacing:0.04em;">01 / 核心经营与研发效能概览</div>
    <h2>关键业务指标全面超越季度基线</h2>
  </div>
  <div class="kpi-row">
    <div class="kpi-card" style="background:#FFFFFF;border:1px solid #DCE0EC;">
      <div class="kpi-label">季度经常性收入 (ARR)</div>
      <div class="kpi-num">¥4,860 万</div>
      <div class="kpi-desc">同比增长 +38.4%，企业级大客户续约率稳定保持在 96.2%。</div>
    </div>
    <div class="kpi-card" style="background:#FFFFFF;border:1px solid #DCE0EC;">
      <div class="kpi-label">端到端交付周期</div>
      <div class="kpi-num">4.2 天</div>
      <div class="kpi-desc">相比上季度缩短 41%，自动化回归测试覆盖率提升至 93.5%。</div>
    </div>
    <div class="kpi-card" style="background:#FFFFFF;border:1px solid #DCE0EC;">
      <div class="kpi-label">线上服务可用性 (SLA)</div>
      <div class="kpi-num">99.98%</div>
      <div class="kpi-desc">核心链路 P95 响应耗时降至 28ms，零重大生产故障。</div>
    </div>
  </div>
  <div style="background:#FFFFFF;border:1px solid #DCE0EC;border-radius:18px;padding:30px 40px;">
    <h3 style="margin:0 0 12px;font-size:26px;">本阶段关键行动结论</h3>
    <ul style="margin:0;padding-left:28px;font-size:22px;line-height:1.65;color:#2C313D;">
      <li>完成全套自研零依赖办公与设计引擎切换，安装包体积大幅精简并实现 100% 离线可用。</li>
      <li>打通内网局域网实时多色光标评审与红笔圈画评论闭环，评审反馈直达 Agent 自动改稿。</li>
    </ul>
  </div>
  <aside>重点解读三项核心量化指标（ARR 增速、交付周期、SLA 可用性），强调质量与效率同步提升。</aside>
</section>
`

	seed := map[string]string{
		"project/deck.json":              string(deckBytes) + "\n",
		"project/deck.css":               deckCSS,
		"project/slides/01-cover.html":   coverHTML,
		"project/slides/02-overview.html": overviewHTML,
	}

	keys := make([]string, 0, len(seed))
	for k := range seed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		dst := filepath.Join(absRoot, filepath.FromSlash(rel))
		if _, statErr := os.Stat(dst); statErr == nil {
			continue
		}
		if err := writeFileAtomic(dst, []byte(seed[rel]), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func escapeHTMLText(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

func normalizeInnerFiles(files map[string]string) map[string]string {
	out := make(map[string]string, len(files))
	for k, v := range files {
		clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(k)), "/")
		clean = strings.TrimPrefix(clean, "project/")
		if clean != "" {
			out[clean] = v
		}
	}
	return out
}

func normalizeProjectPathSet(norm map[string]string, allPaths []string) map[string]bool {
	set := make(map[string]bool, len(norm)+len(allPaths))
	for k := range norm {
		set[k] = true
	}
	for _, p := range allPaths {
		clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "/")
		clean = strings.TrimPrefix(clean, "project/")
		if clean != "" {
			set[clean] = true
		}
	}
	return set
}

// resolveDeckSlides parses all supported `deck.json` slide ordering schemas:
// - `order: ["cover", "metrics"]` or `order: ["slides/01-cover.html", ...]`
// - `slides: ["01-cover", ...]`
// - `slides: [{ id, file, path, src, title }, ...]`
// - `slides: { "01-cover": { file, title }, ... }`
// - `pages: [...]` fallback.
func resolveDeckSlides(deckObj map[string]any, existingPaths map[string]bool) ([]SlideEntry, []Finding) {
	var findings []Finding
	metaByID := map[string]SlideEntry{}
	var slidesOrder []string

	registerCandidate := func(idHint, fileHint, titleHint string) string {
		id := strings.TrimSpace(idHint)
		fileRel := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(fileHint)), "/")
		fileRel = strings.TrimPrefix(fileRel, "project/")

		if id == "" && fileRel == "" {
			return ""
		}
		if fileRel == "" {
			if strings.HasSuffix(strings.ToLower(id), ".html") || strings.HasSuffix(strings.ToLower(id), ".htm") {
				fileRel = strings.TrimPrefix(filepath.ToSlash(id), "project/")
				base := path.Base(fileRel)
				id = strings.TrimSuffix(base, path.Ext(base))
			} else {
				// Prefer existing path if `<id>.html` exists directly under `project/`, else canonical `slides/<id>.html`
				if existingPaths != nil && existingPaths[id+".html"] && !existingPaths["slides/"+id+".html"] {
					fileRel = id + ".html"
				} else {
					fileRel = "slides/" + id + ".html"
				}
			}
		} else if !strings.HasSuffix(strings.ToLower(fileRel), ".html") && !strings.HasSuffix(strings.ToLower(fileRel), ".htm") {
			if existingPaths != nil && existingPaths[fileRel+".html"] {
				fileRel += ".html"
			} else {
				fileRel = "slides/" + strings.TrimPrefix(fileRel, "slides/") + ".html"
			}
		}
		if id == "" {
			base := path.Base(fileRel)
			id = strings.TrimSuffix(base, path.Ext(base))
		}
		prev := metaByID[id]
		if prev.File == "" || fileHint != "" {
			prev.File = fileRel
		}
		prev.ID = id
		if strings.TrimSpace(titleHint) != "" {
			prev.Title = strings.TrimSpace(titleHint)
		}
		metaByID[id] = prev
		return id
	}

	// 1. Parse `slides` (or `pages` if `slides` absent)
	rawSlides := deckObj["slides"]
	if rawSlides == nil {
		rawSlides = deckObj["pages"]
	}
	switch sv := rawSlides.(type) {
	case []any:
		for idx, item := range sv {
			switch it := item.(type) {
			case string:
				if id := registerCandidate(it, "", ""); id != "" {
					slidesOrder = append(slidesOrder, id)
				}
			case map[string]any:
				idStr := firstString(it, "id", "slug", "name")
				fileStr := firstString(it, "file", "path", "src", "html")
				titleStr := firstString(it, "title", "label")
				if idStr == "" && fileStr == "" {
					findings = append(findings, Finding{
						File:    MarkerRelPath,
						Level:   "error",
						Message: fmt.Sprintf("deck.json slides[%d] 缺少 id 或 file 字段。", idx),
					})
					continue
				}
				if id := registerCandidate(idStr, fileStr, titleStr); id != "" {
					slidesOrder = append(slidesOrder, id)
				}
			default:
				findings = append(findings, Finding{
					File:    MarkerRelPath,
					Level:   "error",
					Message: fmt.Sprintf("deck.json slides[%d] 格式无效。", idx),
				})
			}
		}
	case map[string]any:
		keys := make([]string, 0, len(sv))
		for k := range sv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			var fileStr, titleStr string
			if m, ok := sv[k].(map[string]any); ok {
				fileStr = firstString(m, "file", "path", "src")
				titleStr = firstString(m, "title", "label")
			} else if s, ok := sv[k].(string); ok {
				fileStr = s
			}
			if id := registerCandidate(k, fileStr, titleStr); id != "" {
				slidesOrder = append(slidesOrder, id)
			}
		}
	}

	// 2. Parse `order` array (primary sequence in SKILL.md)
	var finalIDs []string
	seen := map[string]bool{}
	if orderArr, ok := deckObj["order"].([]any); ok {
		for idx, item := range orderArr {
			switch it := item.(type) {
			case string:
				id := registerCandidate(it, "", "")
				if id != "" && !seen[id] {
					seen[id] = true
					finalIDs = append(finalIDs, id)
				}
			case map[string]any:
				id := registerCandidate(firstString(it, "id", "name"), firstString(it, "file", "path"), firstString(it, "title"))
				if id != "" && !seen[id] {
					seen[id] = true
					finalIDs = append(finalIDs, id)
				}
			default:
				findings = append(findings, Finding{
					File:    MarkerRelPath,
					Level:   "error",
					Message: fmt.Sprintf("deck.json order[%d] 必须是字符串 ID 或文件对象。", idx),
				})
			}
		}
	}
	// Append any entries from `slides` that were not already listed in `order` (when `order` was omitted or partial)
	if len(finalIDs) == 0 {
		for _, id := range slidesOrder {
			if !seen[id] {
				seen[id] = true
				finalIDs = append(finalIDs, id)
			}
		}
	}

	entries := make([]SlideEntry, 0, len(finalIDs))
	for _, id := range finalIDs {
		entries = append(entries, metaByID[id])
	}
	return entries, findings
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func hasTraversalSegment(rel string) bool {
	if strings.Contains(rel, "\\") {
		return true
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// Check validates `project/deck.json`, ensures every referenced slide `.html` exists and is non-empty,
// and verifies all `/_blob/<id>` references against `blobIDs`.
func Check(files map[string]string, blobIDs []string, allPaths []string) []Finding {
	norm := normalizeInnerFiles(files)
	pathSet := normalizeProjectPathSet(norm, allPaths)

	blobSet := make(map[string]bool, len(blobIDs))
	for _, id := range blobIDs {
		stem := strings.TrimSpace(id)
		if dot := strings.IndexByte(stem, '.'); dot > 0 {
			stem = stem[:dot]
		}
		if stem != "" {
			blobSet[stem] = true
		}
	}

	var findings []Finding
	deckRaw, hasDeck := norm["deck.json"]
	if !hasDeck {
		return []Finding{{
			File:    MarkerRelPath,
			Level:   "error",
			Message: "缺少 project/deck.json 演示文稿索引文件。",
		}}
	}
	if strings.TrimSpace(deckRaw) == "" {
		return []Finding{{
			File:    MarkerRelPath,
			Level:   "error",
			Message: "project/deck.json 内容为空。",
		}}
	}

	var deckObj map[string]any
	if err := json.Unmarshal([]byte(deckRaw), &deckObj); err != nil {
		return []Finding{{
			File:    MarkerRelPath,
			Level:   "error",
			Message: fmt.Sprintf("project/deck.json JSON 语法错误：%v", err),
		}}
	}

	// Check shared stylesheets in `format.shared` if configured
	if fmtObj, ok := deckObj["format"].(map[string]any); ok {
		if sharedArr, ok := fmtObj["shared"].([]any); ok {
			for _, sh := range sharedArr {
				s, _ := sh.(string)
				s = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(s)), "/")
				s = strings.TrimPrefix(s, "project/")
				if s == "" {
					continue
				}
				if hasTraversalSegment(s) {
					findings = append(findings, Finding{
						File:    MarkerRelPath,
						Level:   "error",
						Message: fmt.Sprintf("format.shared 包含越界路径 %q。", s),
					})
				} else if !pathSet[s] {
					findings = append(findings, Finding{
						File:    "project/" + s,
						Level:   "warning",
						Message: fmt.Sprintf("共享样式文件 project/%s 尚未创建。", s),
					})
				}
			}
		}
	}

	entries, parseFindings := resolveDeckSlides(deckObj, pathSet)
	findings = append(findings, parseFindings...)

	for _, entry := range entries {
		if hasTraversalSegment(entry.File) {
			findings = append(findings, Finding{
				File:    MarkerRelPath,
				Level:   "error",
				Message: fmt.Sprintf("幻灯片路径 %q 包含非法越界片段。", entry.File),
			})
			continue
		}
		htmlContent, inTextMap := norm[entry.File]
		if !inTextMap && !pathSet[entry.File] {
			findings = append(findings, Finding{
				File:    "project/" + entry.File,
				Level:   "error",
				Message: fmt.Sprintf("幻灯片文件 project/%s 不存在（由 deck.json 引用）。", entry.File),
			})
			continue
		}
		if inTextMap && strings.TrimSpace(htmlContent) == "" {
			findings = append(findings, Finding{
				File:    "project/" + entry.File,
				Level:   "error",
				Message: fmt.Sprintf("幻灯片文件 project/%s 内容为空。", entry.File),
			})
		}
	}

	// Validate `/_blob/<id>` references across all text files in `project/`
	keys := make([]string, 0, len(norm))
	for k := range norm {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, rel := range keys {
		content := norm[rel]
		if !strings.Contains(content, "/_blob/") {
			continue
		}
		lines := strings.Split(content, "\n")
		seenOnLine := map[string]bool{}
		for idx, line := range lines {
			matches := blobRefRe.FindAllStringSubmatch(line, -1)
			for _, m := range matches {
				id := m[1]
				if dot := strings.IndexByte(id, '.'); dot > 0 {
					id = id[:dot]
				}
				dedup := fmt.Sprintf("%d:%s", idx+1, id)
				if seenOnLine[dedup] {
					continue
				}
				seenOnLine[dedup] = true
				if id != "" && !blobSet[id] {
					findings = append(findings, Finding{
						File:    "project/" + rel,
						Level:   "error",
						Line:    idx + 1,
						Message: fmt.Sprintf("引用的素材 /_blob/%s 不存在。", id),
					})
				}
			}
		}
	}

	if findings == nil {
		return []Finding{}
	}
	return findings
}

// ---------------------------------------------------------------------------
// Compact phone shell (< 768px, `?al_compact=1`, or __AGENTLITE_SET_COMPACT).
//
// The editor page is an embedded file, so the shell is spliced in here: its CSS
// goes right before <body> (after the injected theme CSS, so it wins on order)
// and its script goes inside the editor's own closure. That lets the shell call
// the editor's state, render and save functions directly, with no second copy.
// ---------------------------------------------------------------------------

var composedEditorHTML = composeCompactShell(embeddedEditorHTML)

// composeCompactShell returns page unchanged when it no longer has the expected
// shape, so a changed page loses the compact shell but keeps the desktop editor.
func composeCompactShell(page string) string {
	bodyAt := strings.Index(page, "<body>")
	scriptEnd := strings.LastIndex(page, "</script>")
	if bodyAt < 0 || scriptEnd < bodyAt {
		return page
	}
	closureEnd := strings.LastIndex(page[:scriptEnd], "})();")
	if closureEnd < bodyAt {
		return page
	}
	return page[:bodyAt] +
		"<style id=\"__al_compact_css__\">" + compactShellCSS + "</style>\n" +
		page[bodyAt:closureEnd] + compactShellJS + "\n" + page[closureEnd:]
}

// Raw strings below must stay free of backticks.
const compactShellCSS = `
.alc-ui{display:none}
html.al-compact .alc-ui{display:flex}
html.al-compact .alc-ui[hidden]{display:none}
html.al-compact .app{display:flex;flex-direction:column;height:100vh;height:100dvh}
.alc-ui,.alc-ui *{box-sizing:border-box}
.alc-bar{align-items:center;gap:6px;flex:none;min-height:46px;padding:6px 10px;background:var(--m3-surface);color:var(--m3-ink);z-index:30}
.alc-btn{display:inline-flex;align-items:center;justify-content:center;gap:4px;flex:none;height:32px;min-width:32px;padding:0 12px;border:0;border-radius:16px;background:var(--m3-container);color:var(--m3-ink);font:inherit;font-size:12.5px;font-weight:500;line-height:1;white-space:nowrap;cursor:pointer;touch-action:manipulation}
.alc-btn:hover:not(:disabled){background:var(--m3-high)}
.alc-btn:active:not(:disabled){transform:scale(.97)}
.alc-btn:focus-visible,.alc-in:focus-visible{outline:2px solid var(--m3-primary);outline-offset:1px}
.alc-btn:disabled{opacity:.4;cursor:not-allowed}
.alc-btn.pri,.alc-btn.pri:hover:not(:disabled){background:var(--m3-primary);color:var(--m3-on-primary)}
.alc-btn.ton,.alc-btn.ton:hover:not(:disabled),.alc-btn[aria-pressed="true"],.alc-btn[aria-pressed="true"]:hover{background:var(--m3-sec-container);color:var(--m3-on-sec-container);font-weight:600}
.alc-btn.bad{color:var(--reject)}
.alc-btn.bad.arm{background:var(--reject-bg);font-weight:600}
.alc-btn.ico{padding:0;width:32px}
.alc-grow{flex:1 1 auto;min-width:0}
.alc-trunc{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.alc-scrim{position:fixed;inset:0;z-index:940;flex-direction:column;justify-content:flex-end;background:rgba(16,18,24,.36)}
.alc-scrim.clear{background:none;pointer-events:none}
.alc-scrim.clear .alc-sheet{pointer-events:auto}
.alc-sheet{display:flex;flex-direction:column;width:100%;max-width:640px;max-height:78%;margin:0 auto;border-radius:22px 22px 0 0;background:var(--m3-low);color:var(--m3-ink);box-shadow:var(--m3-elev-3);animation:alcUp .22s var(--al-out,cubic-bezier(.16,1,.3,1)) both}
.alc-sheet.tall{height:78%}
.alc-head{display:flex;align-items:center;gap:8px;flex:none;padding:12px 12px 8px 18px}
.alc-head strong{flex:1 1 auto;min-width:0;font-size:14.5px;font-weight:600;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.alc-body{flex:1 1 auto;min-height:0;overflow-y:auto;overscroll-behavior:contain;display:flex;flex-direction:column;gap:14px;padding:4px 16px calc(18px + env(safe-area-inset-bottom,0px))}
.alc-body>*{flex:none}
.alc-foot{display:flex;align-items:center;gap:6px;flex:none;padding:8px 12px calc(10px + env(safe-area-inset-bottom,0px));background:var(--m3-low)}
.alc-sec{display:flex;flex-direction:column;gap:8px}
.alc-lab{font-size:11.5px;font-weight:600;color:var(--m3-ink-2)}
.alc-row{display:flex;align-items:center;flex-wrap:wrap;gap:6px}
.alc-in{width:100%;min-width:0;border:1px solid var(--m3-outline);border-radius:12px;background:var(--m3-lowest);color:var(--m3-ink);font:inherit;font-size:14px;line-height:1.45;padding:8px 12px;outline:none;user-select:text;-webkit-user-select:text}
.alc-in:focus{border-color:var(--m3-primary)}
.alc-in:read-only{color:var(--m3-ink-2)}
textarea.alc-in{display:block;resize:none;overflow:hidden}
.alc-hint{font-size:12px;line-height:1.5;color:var(--m3-ink-2)}
.alc-color{display:inline-flex;align-items:center;gap:7px;height:32px;padding:0 12px;border-radius:16px;background:var(--m3-container);font-size:12.5px;font-weight:500}
.alc-color input{width:20px;height:20px;padding:0;border:0;border-radius:50%;background:transparent}
@media (pointer:coarse){html.al-compact .alc-in{font-size:16px}}
@keyframes alcUp{from{transform:translateY(24px);opacity:0}to{transform:none;opacity:1}}
@media (prefers-reduced-motion:reduce){.alc-sheet{animation:none}}
html.al-compact aside.right-rail.lo-rail{position:fixed;top:auto;left:0;right:0;bottom:0;width:100%;height:56%;z-index:930;border-left:0;border-radius:22px 22px 0 0;box-shadow:var(--m3-elev-3)}
html.al-compact .lo-rail-resizer{display:none}
html.al-compact .toast,html.al-compact .toast.show{pointer-events:none!important}
html.al-compact header.topbar,html.al-compact .subbar,html.al-compact #notes-bar,html.al-compact .rail-top{display:none}
html.al-compact .workspace{display:flex;flex-direction:column;flex:1 1 0;min-height:0}
html.al-compact .stage-panel{display:flex;flex-direction:column;flex:1 1 0;margin:0;border-radius:0;background:var(--m3-surface)}
html.al-compact .center-col{flex:1 1 0;min-height:0;background:var(--m3-surface)}
html.al-compact .stage-viewport{flex:none;padding:4px 15px 8px;overflow:hidden}
html.al-compact .stage-frame{border-radius:10px}
html.al-compact .slide-scope-root [contenteditable="true"]{outline-width:4px;outline-color:rgba(51,92,189,.4)}
html.al-compact .slide-scope-root .__slide_selected_el__{outline-width:9px!important}
html.al-compact .thumb-rail{order:2;flex:none;padding-bottom:env(safe-area-inset-bottom,0px);background:var(--m3-low)}
html.al-compact .thumb-list{flex:none;flex-direction:row;gap:6px;overflow-x:auto;overflow-y:hidden;padding:0 12px 10px;overscroll-behavior-x:contain}
html.al-compact .thumb-card{flex:none;position:relative;padding:3px;gap:0;border-radius:10px;background:transparent}
html.al-compact .thumb-card.active{border-color:var(--m3-primary);background:transparent}
html.al-compact .thumb-viewport{width:96px;height:54px;border-radius:6px}
html.al-compact .thumb-scaler{transform:scale(.05)}
html.al-compact .thumb-header{position:absolute;left:7px;bottom:7px;z-index:2;padding:1px 5px;border-radius:6px;background:rgba(16,18,24,.66)}
html.al-compact .thumb-header .thumb-num,html.al-compact .thumb-card.active .thumb-num{color:#fff;font-size:10px;line-height:1.3}
html.al-compact .thumb-title{display:none}
html.al-compact .source-drawer.open{flex:1 1 0;height:auto;min-height:0}
html.al-compact .source-head{flex-wrap:wrap;padding:8px 12px}
html.al-compact .source-head strong{display:none}
html.al-compact .source-editors{grid-template-columns:1fr;grid-template-rows:1.5fr 1fr}
html.al-compact .modal-card{padding:16px}
html.al-compact .toast{left:16px;right:16px;top:54px;bottom:auto;width:fit-content;margin:0 auto;text-align:center}
html.al-compact .present-controls{gap:6px;padding:6px 8px;flex-wrap:wrap;justify-content:center;max-width:calc(100vw - 16px)}
#alc-count{font-weight:600;font-variant-numeric:tabular-nums;font-size:13px;white-space:nowrap}
#alc-save{font-size:11.5px;color:var(--m3-ink-2)}
#alc-save.reject{color:var(--reject)}
#alc-copy{flex:1 1 0;min-height:0;flex-direction:column;gap:8px;overflow-y:auto;overscroll-behavior:contain;padding:8px 15px 12px;border-top:1px solid var(--m3-line)}
#alc-copy>*{flex:none}
.alc-copyhead{display:flex;align-items:baseline;justify-content:space-between;gap:8px}
.alc-field{display:flex;flex-direction:column;gap:3px}
.alc-field>span{font-size:11px;font-weight:500;color:var(--m3-ink-2)}
.alc-field.on .alc-in{border-color:var(--m3-primary)}
.alc-film{align-items:center;gap:6px;padding:7px 12px}
.alc-film .alc-btn{flex:1 1 0;height:28px;padding:0 6px;font-size:12px}
.alc-tpl{display:grid;grid-template-columns:1fr 1fr;gap:6px}
`

const compactShellJS = `
/* AgentLite compact phone shell. Lives inside the editor closure, so it drives the
   editor's own state, render and save functions instead of keeping a second copy. */
const alc = (() => {
  const root = document.documentElement;
  const listeners = [];
  const hasWidth = () => window.innerWidth > 0;
  let forced = /[?&]al_compact=1(?:&|$)/.test(location.search);
  let seenNarrow = hasWidth() && window.innerWidth < 768;
  let manual = null;
  let on = null;
  function apply() {
    const next = manual !== null ? manual : (forced || window.innerWidth < 768);
    if (next === on) return on;
    on = next;
    root.classList.toggle('al-compact', on);
    if (on) document.body.dataset.compact = '1';
    else delete document.body.dataset.compact;
    listeners.forEach((fn) => fn(on));
    return on;
  }
  window.addEventListener('resize', () => {
    if (hasWidth()) {
      if (window.innerWidth < 768) seenNarrow = true;
      else if (seenNarrow) forced = false;
    }
    apply();
  });
  window.__AGENTLITE_SET_COMPACT = function (value) {
    manual = value === null || value === undefined ? null : !!value;
    return apply();
  };
  function h(tag, props, ...kids) {
    const node = document.createElement(tag);
    for (const [key, value] of Object.entries(props || {})) {
      if (value === undefined || value === null || value === false) continue;
      if (key.startsWith('on')) node.addEventListener(key.slice(2), value);
      else if (key === 'class') node.className = value;
      else if (key in node && key !== 'list') node[key] = value;
      else node.setAttribute(key, value === true ? '' : value);
    }
    if (tag === 'button') node.type = 'button';
    node.append(...kids.flat().filter((kid) => kid !== null && kid !== undefined && kid !== false));
    return node;
  }
  const btn = (label, onclick, cls, props) => h('button', { class: 'alc-btn ' + (cls || ''), onclick, ...(props || {}) }, label);
  const section = (label, ...kids) => h('div', { class: 'alc-sec' }, h('div', { class: 'alc-lab' }, label), ...kids);
  let openSheet = null;
  function sheet(title, opts) {
    const heading = h('strong', {}, title);
    const actions = h('div', { class: 'alc-row' });
    const body = h('div', { class: 'alc-body' });
    const foot = h('div', { class: 'alc-foot', hidden: true });
    foot.style.display = 'none';
    const card = h('section', { class: 'alc-sheet ' + ((opts && opts.cls) || ''), role: 'dialog', 'aria-modal': opts && opts.modeless ? null : 'true', 'aria-label': title, tabIndex: -1 },
      h('div', { class: 'alc-head' }, heading, actions, btn('完成', () => api.close())), body, foot);
    const scrim = h('div', { class: 'alc-ui alc-scrim' + (opts && opts.modeless ? ' clear' : ''), hidden: true }, card);
    let returnTo = null;
    const api = {
      modeless: !!(opts && opts.modeless),
      heading, actions, body, foot, card,
      get isOpen() { return !scrim.hidden; },
      open() {
        if (openSheet && openSheet !== api) openSheet.close();
        if (!api.isOpen) returnTo = document.activeElement;
        openSheet = api;
        scrim.hidden = false;
        card.focus({ preventScroll: true });
        if (opts && opts.onOpen) opts.onOpen();
      },
      close() {
        if (!api.isOpen) return;
        if (scrim.contains(document.activeElement)) document.activeElement.blur();
        scrim.hidden = true;
        if (openSheet === api) openSheet = null;
        if (opts && opts.onClose) opts.onClose();
        if (returnTo && returnTo.isConnected) returnTo.focus({ preventScroll: true });
        returnTo = null;
      },
      showFoot(...kids) { foot.hidden = false; foot.style.display = ''; foot.replaceChildren(...kids); }
    };
    scrim.addEventListener('pointerdown', (e) => { if (e.target === scrim) { e.preventDefault(); api.close(); } });
    document.body.append(scrim);
    return api;
  }
  /* Keys typed in the shell must not reach canvas-level shortcuts such as Delete or arrows. */
  window.addEventListener('keydown', (e) => {
    if (!on || !openSheet || e.isComposing) return;
    if (e.key === 'Escape') { e.preventDefault(); e.stopImmediatePropagation(); openSheet.close(); return; }
    if (e.key === 'Tab' && !openSheet.modeless) {
      const items = [...openSheet.card.querySelectorAll('button,input,textarea,select')].filter((n) => !n.disabled && n.offsetParent);
      if (!items.length) return;
      const edge = e.shiftKey ? items[0] : items[items.length - 1];
      if (document.activeElement === edge || document.activeElement === openSheet.card && e.shiftKey) {
        e.preventDefault();
        (e.shiftKey ? items[items.length - 1] : items[0]).focus();
      }
    }
  }, true);
  /* One accidental tap must not remove content: the first tap arms, the second runs. */
  function confirmBtn(label, armed, run, cls) {
    let timer = 0;
    const node = btn(label, () => {
      if (timer) { clearTimeout(timer); reset(); run(); return; }
      node.classList.add('arm'); node.textContent = armed;
      timer = setTimeout(reset, 2600);
    }, 'bad ' + (cls || ''));
    function reset() { timer = 0; node.classList.remove('arm'); node.textContent = label; }
    return node;
  }
  function grow(area) {
    area.style.height = 'auto';
    area.style.height = Math.min(200, area.scrollHeight + 2) + 'px';
    area.style.overflowY = area.scrollHeight > 200 ? 'auto' : 'hidden';
  }
  const tap = (id) => { const n = document.getElementById(id); if (n) n.click(); };
  const hubBack = () => {
    const link = document.getElementById('__lo_hub_back_btn__');
    return link ? btn('返回工作台', () => link.click()) : null;
  };
  /* The rail may be open from a desktop visit; a phone card starts on the content instead.
     Only the class changes, so the saved desktop preference stays as it was. */
  function parkRail(rail, setOpen, isOpen, onPark) {
    let wasOpen = false;
    const sync = (compact) => {
      if (compact) { wasOpen = isOpen(); if (onPark) onPark(); else rail.classList.add('collapsed'); }
      else if (wasOpen) { wasOpen = false; setOpen(true); }
    };
    listeners.push(sync);
    if (on) sync(true);
  }
  listeners.push((compact) => { if (!compact && openSheet) openSheet.close(); });
  return { h, btn, section, sheet, confirmBtn, grow, tap, hubBack, parkRail, apply, onChange: (fn) => listeners.push(fn), get on() { return !!on; } };
})();
(() => {
  const { h, btn, section } = alc;
  const stage = $('slide-stage-root');
  /* ---- text <-> markup mapping: edits keep inline spans, colours and line breaks ---- */
  function textUnits(el) {
    const pre = getComputedStyle(el).whiteSpace.startsWith('pre');
    const units = [];
    const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
    const isGap = (u) => u && u.ch === ' ';
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      if (node.nodeType === 1) {
        if (node.tagName !== 'BR') continue;
        if (!pre && isGap(units[units.length - 1])) units.pop();
        units.push({ ch: '\n', node, br: true });
        continue;
      }
      for (let i = 0; i < node.data.length; i++) {
        const ch = node.data[i];
        if (!pre && /[ \t\r\n\f]/.test(ch)) {
          const last = units[units.length - 1];
          if (!last || last.br) continue;
          if (isGap(last)) { if (last.node === node) last.len = i + 1 - last.off; continue; }
          units.push({ ch: ' ', node, off: i, len: 1 });
        } else units.push({ ch, node, off: i, len: 1 });
      }
    }
    if (!pre && isGap(units[units.length - 1])) units.pop();
    return { units, pre };
  }
  const readText = (el) => textUnits(el).units.map((u) => u.ch).join('');
  function writeText(el, value) {
    const { units, pre } = textUnits(el);
    let next = String(value).replace(/\r\n?/g, '\n');
    if (!pre) next = next.replace(/[ \t\f]+/g, ' ').replace(/ ?\n ?/g, '\n').replace(/^ | $/g, '');
    const prev = units.map((u) => u.ch).join('');
    if (prev === next) return false;
    const max = Math.min(prev.length, next.length);
    let head = 0;
    while (head < max && prev[head] === next[head]) head++;
    if (head && /[\uD800-\uDBFF]/.test(prev[head - 1])) head--;
    let tail = 0;
    while (tail < max - head && prev[prev.length - 1 - tail] === next[next.length - 1 - tail]) tail++;
    if (tail && /[\uDC00-\uDFFF]/.test(prev[prev.length - tail])) tail--;
    const gone = units.slice(head, units.length - tail);
    const added = next.slice(head, next.length - tail);
    let node = null;
    let off = 0;
    const beside = (br, after) => {
      const text = document.createTextNode('');
      if (after) br.after(text); else br.before(text);
      node = text; off = 0;
    };
    const first = gone[0];
    const before = units[head - 1];
    if (first && !first.br) { node = first.node; off = first.off; }
    else if (first) beside(first.node, false);
    else if (before && !before.br) { node = before.node; off = before.off + before.len; }
    else if (before) beside(before.node, true);
    else if (units[0] && !units[0].br) { node = units[0].node; off = units[0].off; }
    else if (units[0]) beside(units[0].node, false);
    else {
      node = document.createTreeWalker(el, NodeFilter.SHOW_TEXT).nextNode();
      if (!node) { node = document.createTextNode(''); el.append(node); }
    }
    for (let i = gone.length - 1; i >= 0; i--) {
      if (gone[i].br) gone[i].node.remove();
      else gone[i].node.deleteData(gone[i].off, gone[i].len);
    }
    const lines = added.split('\n');
    node.insertData(off, lines[0]);
    off += lines[0].length;
    for (let i = 1; i < lines.length; i++) {
      const rest = node.splitText(off);
      rest.before(document.createElement('br'));
      rest.insertData(0, lines[i]);
      node = rest; off = lines[i].length;
    }
    return true;
  }
  /* ---- top bar ---- */
  const count = h('span', { id: 'alc-count' });
  const save = h('span', { id: 'alc-save', class: 'alc-trunc alc-grow', role: 'status' });
  const addBtn = btn('+ 新建页', () => openNewSlideModal(), 'ton');
  const propsBtn = btn('属性/版式', () => openProps());
  document.querySelector('.app').prepend(h('div', { class: 'alc-ui alc-bar' },
    count, save, addBtn, btn('放映', () => alc.tap('present-btn'), 'pri'), propsBtn));
  const syncSave = () => {
    save.textContent = $('save-pill').textContent;
    save.classList.toggle('reject', $('save-pill').classList.contains('reject'));
  };
  new MutationObserver(syncSave).observe($('save-pill'), { childList: true, characterData: true, subtree: true, attributes: true });
  /* ---- copy panel ---- */
  const panel = h('div', { class: 'alc-ui', id: 'alc-copy' });
  $('stage-viewport').after(panel);
  let fields = [];
  let panelKey = '';
  const KIND = { H1: '主标题', H2: '标题', H3: '小标题', H4: '小标题', LI: '列表项', TH: '表头', TD: '单元格', BLOCKQUOTE: '引用' };
  function textBoxes() {
    return [...stage.querySelectorAll('[contenteditable="true"]')].filter((el) => {
      const outer = el.parentElement.closest('[contenteditable="true"]');
      return !outer || !stage.contains(outer);
    });
  }
  function markField(el) {
    fields.forEach((f) => f.wrap.classList.toggle('on', !!el && f.el === el));
  }
  function selectOnStage(el) {
    stage.querySelectorAll('.__slide_selected_el__').forEach((n) => n.classList.remove('__slide_selected_el__'));
    state.selectedEl = el;
    el.classList.add('__slide_selected_el__');
    markField(el);
  }
  function buildEditPanel(boxes) {
    const seen = {};
    fields = boxes.map((el) => {
      const kind = KIND[el.tagName] || '文本';
      seen[kind] = (seen[kind] || 0) + 1;
      const field = { el, kind, wrap: null, area: null };
      field.area = h('textarea', { class: 'alc-in', rows: 1, spellcheck: false });
      field.area.addEventListener('focus', () => selectOnStage(field.el));
      field.area.addEventListener('input', () => {
        alc.grow(field.area);
        if (writeText(field.el, field.area.value)) scheduleAutoSave();
      });
      field.wrap = h('label', { class: 'alc-field' }, h('span', {}, kind + (seen[kind] > 1 ? ' ' + seen[kind] : '')), field.area);
      return field;
    });
    const notes = h('textarea', { class: 'alc-in', id: 'alc-notes', rows: 2, readOnly: !canEdit(), placeholder: '写下本页的演讲提示，放映时按 N 查看' });
    notes.addEventListener('input', () => {
      alc.grow(notes);
      $('notes-input').value = notes.value.replace(/\s*\n\s*/g, ' ');
      scheduleAutoSave();
    });
    panel.replaceChildren(
      h('div', { class: 'alc-copyhead' }, h('span', { class: 'alc-lab' }, '本页文案与备注速改'), h('span', { class: 'alc-hint' }, fields.length + ' 处文案')),
      ...(fields.length ? fields.map((f) => f.wrap) : [h('div', { class: 'alc-hint' }, canEdit() ? '本页还没有文字，可在「属性/版式」里插入文本块。' : '当前为只读，可点选缩略图浏览各页。')]),
      h('label', { class: 'alc-field' }, h('span', {}, '演讲者备注'), notes));
  }
  function buildAnnotatePanel() {
    fields = [];
    const kinds = [['element', '点选元素'], ['box', '红框圈选'], ['pen', '红笔圈画']];
    const row = h('div', { class: 'alc-row' });
    const draw = () => row.replaceChildren(...kinds.map(([id, label]) => btn(label, () => {
      document.querySelector('#ann-kind-seg [data-ann="' + id + '"]').click(); draw();
    }, '', { 'aria-pressed': String(state.annTool === id) })));
    draw();
    panel.replaceChildren(h('span', { class: 'alc-lab' }, '点选 / 红笔圈画'), row,
      h('div', { class: 'alc-hint' }, '在上方画面标出要改的位置，再写评论；@ 提及 AI 助手即可让它修改。'),
      h('div', { class: 'alc-row' }, btn('写评论', () => setRailOpen(true), 'pri'), btn('清空痕迹', () => alc.tap('clear-marks-btn')),
        btn('返回直接编辑', () => setMode('edit'))));
  }
  function syncPanel() {
    if (!alc.on) return;
    panel.hidden = state.mode === 'source';
    if (panel.hidden) return;
    if (state.mode === 'annotate') {
      if (panelKey !== 'annotate') { panelKey = 'annotate'; buildAnnotatePanel(); }
      return;
    }
    const boxes = textBoxes();
    const key = [state.activeId, canEdit(), boxes.map((el) => KIND[el.tagName] || '').join()].join('|');
    const sameSlide = panelKey.split('|')[0] === state.activeId;
    if (key !== panelKey) {
      const at = panel.scrollTop;
      buildEditPanel(boxes);
      panelKey = key;
      panel.scrollTop = sameSlide ? at : 0;
    }
    fields.forEach((f, i) => {
      f.el = boxes[i];
      if (f.area === document.activeElement) return;
      const text = readText(f.el);
      if (f.area.value !== text || !f.area.style.height) { f.area.value = text; alc.grow(f.area); }
    });
    const notes = $('alc-notes');
    if (notes !== document.activeElement) { notes.value = $('notes-input').value; alc.grow(notes); }
    markField(state.selectedEl);
  }
  stage.addEventListener('input', syncPanel);
  stage.addEventListener('click', () => { if (alc.on && state.mode === 'edit') markField(state.selectedEl && state.selectedEl.closest('[contenteditable="true"]')); });
  $('insert-text-btn').addEventListener('click', syncPanel);
  /* ---- filmstrip ---- */
  const left = btn('‹ 前移', () => alc.tap('move-up-btn'));
  const right = btn('后移 ›', () => alc.tap('move-down-btn'));
  const dup = btn('复制本页', () => alc.tap('dup-slide-btn'));
  const del = alc.confirmBtn('删除本页', '确认删除', () => alc.tap('del-slide-btn'));
  document.querySelector('.thumb-rail').prepend(h('div', { class: 'alc-ui alc-film' }, left, right, dup, del));
  let shownId = '';
  function revealThumb() {
    if (!alc.on) { shownId = ''; return; }
    const at = state.activeId + '@' + state.deck.order.indexOf(state.activeId);
    if (shownId === at) return;
    const card = $('thumb-list').querySelector('.thumb-card.active');
    if (!card) return;
    shownId = at;
    $('thumb-list').scrollLeft = card.offsetLeft - ($('thumb-list').clientWidth - card.offsetWidth) / 2;
  }
  function syncBar() {
    const idx = state.deck.order.indexOf(state.activeId);
    const edit = canEdit();
    count.textContent = $('slide-counter-pill').textContent;
    addBtn.disabled = dup.disabled = !edit;
    left.disabled = !edit || idx <= 0;
    right.disabled = !edit || idx >= state.deck.order.length - 1;
    del.disabled = !edit || state.deck.order.length <= 1;
  }
  /* ---- properties / layout sheet ---- */
  const props = alc.sheet('属性/版式');
  async function setMode(mode) {
    document.querySelector('#mode-seg [data-mode="' + mode + '"]').click();
  }
  function colorProxy(label, id) {
    const source = $(id);
    const input = h('input', { type: 'color', value: source.value, 'aria-label': label });
    input.addEventListener('input', () => { source.value = input.value; source.dispatchEvent(new Event('input', { bubbles: true })); });
    return h('label', { class: 'alc-color' }, label, input);
  }
  function openProps() {
    const edit = canEdit();
    const target = state.selectedEl && state.selectedEl.isConnected ? readText(state.selectedEl).slice(0, 18) : '';
    const act = (name) => () => document.querySelector('#edit-tools-group [data-style-act="' + name + '"]').click();
    const title = h('input', { class: 'alc-in', value: $('deck-title-input').value, readOnly: !edit, 'aria-label': '演示文稿标题' });
    title.addEventListener('change', () => { $('deck-title-input').value = title.value; $('deck-title-input').dispatchEvent(new Event('change')); });
    const go = (fn) => () => { props.close(); fn(); };
    const layouts = [['cover', '封面页'], ['twocol', '双栏对比'], ['metrics', '核心指标'], ['timeline', '里程碑']];
    props.body.replaceChildren(
      section('模式', h('div', { class: 'alc-row' }, ...[['edit', '直接编辑'], ['annotate', '点选 / 红笔'], ['source', 'HTML 源码']].map(([id, label]) =>
        btn(label, go(() => setMode(id)), '', { 'aria-pressed': String(state.mode === id) })))),
      ...(edit && state.mode === 'edit' ? [
        section(target ? '选中文字：' + target : '文字样式（未选中时作用于标题）', h('div', { class: 'alc-row' },
          btn('A-', act('fontDown'), '', { 'aria-label': '减小字号' }), btn('A+', act('fontUp'), '', { 'aria-label': '增大字号' }), btn('粗体', act('bold')), btn('左对齐', act('alignL')), btn('居中', act('alignC')),
          colorProxy('字色', 'fg-color-picker'), colorProxy('背景', 'bg-color-picker'))),
        section('插入到本页', h('div', { class: 'alc-row' }, btn('文本块', go(() => alc.tap('insert-text-btn'))), btn('图片', go(() => alc.tap('insert-img-btn')))))
      ] : []),
      ...(edit ? [section('按版式新建一页', h('div', { class: 'alc-tpl' }, ...layouts.map(([id, label]) => btn(label, go(() => createSlideFromTemplate(id))))))] : []),
      section('文稿', title, h('div', { class: 'alc-row' },
        btn('评论', go(() => setRailOpen(true))), btn('共享', go(() => alc.tap('share-btn'))), btn('历史版本', go(() => alc.tap('history-btn'))),
        ...[['pptx', '导出 PPTX'], ['pdf', '导出 PDF'], ['html', '导出网页']].map(([id, label]) => btn(label, go(() => document.querySelector('#export-menu [data-export="' + id + '"]').click()))),
        alc.hubBack())));
    props.open();
  }
  /* ---- hook the editor's own renders ---- */
  const baseStage = renderActiveSlideStage;
  renderActiveSlideStage = function () { baseStage(); syncPanel(); };
  const baseThumbs = renderThumbnails;
  renderThumbnails = function () { baseThumbs(); revealThumb(); };
  const baseHeader = renderHeaderStatus;
  renderHeaderStatus = function () { baseHeader(); syncBar(); };
  const baseMode = applyModeUI;
  applyModeUI = function () {
    /* Desktop opens the rail beside the stage here; on a phone it would cover the tools. */
    const railWasOpen = !$('right-rail').classList.contains('collapsed');
    const pref = railPref.get();
    baseMode();
    if (alc.on && !railWasOpen) { $('right-rail').classList.add('collapsed'); railPref.set(pref); }
  };
  const baseScale = updateStageScale;
  updateStageScale = function () {
    if (!alc.on) { baseScale(); return; }
    /* Same scaling path as desktop, only fed the phone width: 400px card -> 368px stage. */
    const zoom = state.zoomMode;
    const wide = Math.max(200, window.innerWidth - 32) / SLIDE_W;
    const tall = Math.max(120, window.innerHeight * 0.46) / SLIDE_H;
    state.zoomMode = String(Math.min(wide, tall));
    try { baseScale(); } finally { state.zoomMode = zoom; }
  };
  alc.parkRail($('right-rail'), setRailOpen, () => !$('right-rail').classList.contains('collapsed'));
  alc.onChange(() => { panelKey = ''; shownId = ''; syncSave(); syncBar(); syncPanel(); updateStageScale(); revealThumb(); });
  alc.apply();
})();
`
