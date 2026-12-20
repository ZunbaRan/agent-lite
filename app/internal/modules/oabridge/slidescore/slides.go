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
	return embeddedEditorHTML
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
      <li>打通内网局域网实时多色光标评审与红笔圈画批注闭环，评审反馈直达 Agent 自动改稿。</li>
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
