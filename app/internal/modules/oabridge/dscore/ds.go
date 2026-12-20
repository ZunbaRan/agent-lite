package dscore

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MarkerRelPath identifies a Design System Studio artifact folder.
const MarkerRelPath = "project/design-system.json"

//go:embed ds_ui/index.html
var embeddedEditorHTML string

// EditorHTML returns the self-owned Chinese 4-skin Design System Studio web editor HTML.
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

// IsDesignSystemFolder reports whether absRoot contains `project/design-system.json`.
func IsDesignSystemFolder(absRoot string) bool {
	if strings.TrimSpace(absRoot) == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(absRoot, filepath.FromSlash(MarkerRelPath)))
	return err == nil && !st.IsDir()
}

// ReadTitle reads the human-readable title from `project/design-system.json`.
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
		return "设计系统"
	}
	return base
}

var (
	blobRefRe       = regexp.MustCompile(`/_blob/([0-9a-zA-Z_-]+)`)
	nsCleanRe       = regexp.MustCompile(`[^a-z0-9-]+`)
	tokenNameSlugRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
	dtcgAliasRe     = regexp.MustCompile(`^\{([^{}]+)\}$`)
)

const (
	readmeBeginMarker = "<!-- BEGIN GENERATED TOKENS -->"
	readmeEndMarker   = "<!-- END GENERATED TOKENS -->"
)

func slugifyNamespace(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, " ", "-")
	s = nsCleanRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return s
}

func sanitizeVarSegment(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "--")
	// Convert camelCase to kebab-case gently while preserving existing hyphens.
	var b strings.Builder
	runes := []rune(s)
	for i, r := range runes {
		if r >= 'A' && r <= 'Z' {
			if i > 0 && runes[i-1] != '-' && runes[i-1] != '_' && !(runes[i-1] >= 'A' && runes[i-1] <= 'Z') {
				b.WriteByte('-')
			}
			b.WriteRune(r + ('a' - 'A'))
		} else if r == '_' || r == ' ' || r == '.' || r == '/' {
			b.WriteByte('-')
		} else {
			b.WriteRune(r)
		}
	}
	cleaned := tokenNameSlugRe.ReplaceAllString(b.String(), "-")
	cleaned = strings.ToLower(strings.Trim(cleaned, "-"))
	for strings.Contains(cleaned, "--") {
		cleaned = strings.ReplaceAll(cleaned, "--", "-")
	}
	return cleaned
}

func writeFileAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".ds-tmp-*")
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

// Scaffold initializes a new `design-system` project directory with:
// - `project/design-system.json`
// - `project/tokens.json` (brand, surface, text, semantic colors in light/dark, typography, spacing, radius, shadows)
// - `project/README.md`
// - `project/components/Button/preview.html`
// - compiled `project/tokens.css`, `project/manifest.json`, and `project/api/Button.md`.
func Scaffold(absRoot, title string) error {
	if strings.TrimSpace(absRoot) == "" {
		return errors.New("absRoot is required")
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "企业设计系统"
	}
	ns := slugifyNamespace(title)
	if ns == "" {
		ns = "ds"
	}

	now := time.Now().UTC().Format(time.RFC3339)
	dsMeta := map[string]any{
		"v":         1,
		"title":     title,
		"namespace": ns,
		"updatedAt": now,
		"groups":    []string{"品牌标识", "图标与插画"},
		"assetGroups": map[string]any{
			"品牌标识": map[string]any{
				"name":  "品牌标识",
				"tile":  "m",
				"order": []string{},
				"files": map[string]any{},
			},
			"图标与插画": map[string]any{
				"name":  "图标与插画",
				"tile":  "s",
				"order": []string{},
				"files": map[string]any{},
			},
		},
	}
	dsBytes, err := json.MarshalIndent(dsMeta, "", "  ")
	if err != nil {
		return err
	}

	tokensDoc := map[string]any{
		"name":      title,
		"namespace": ns,
		"version":   1,
		"color": map[string]any{
			"themes": []map[string]string{
				{"id": "light", "name": "浅色模式 (Light)"},
				{"id": "dark", "name": "深色模式 (Dark)"},
			},
			"tokens": []map[string]any{
				{"name": "bg-canvas", "value": map[string]string{"light": "#F4F6FB", "dark": "#16171D"}, "usage": "页面底层画布背景"},
				{"name": "surface", "value": map[string]string{"light": "#FFFFFF", "dark": "#20222A"}, "usage": "卡片与主容器表面"},
				{"name": "surface-subtle", "value": map[string]string{"light": "#EBEEF5", "dark": "#292C36"}, "usage": "次级填充与分组底色"},
				{"name": "ink", "value": map[string]string{"light": "#17191F", "dark": "#F2F4F8"}, "usage": "主标题与正文文字"},
				{"name": "ink-muted", "value": map[string]string{"light": "#4A4F5C", "dark": "#B2B7C4"}, "usage": "辅助说明与次级标签"},
				{"name": "border", "value": map[string]string{"light": "#DCE0EC", "dark": "#363A47"}, "usage": "1px 容器分割线与描边"},
				{"name": "brand-primary", "value": map[string]string{"light": "#2952B3", "dark": "#8EB0F5"}, "usage": "品牌主操作按钮与强调态"},
				{"name": "brand-on-primary", "value": map[string]string{"light": "#FFFFFF", "dark": "#12151E"}, "usage": "品牌主色上的高对比文字"},
				{"name": "semantic-success", "value": map[string]string{"light": "#136C38", "dark": "#7FE7B8"}, "usage": "成功与达标语义色"},
				{"name": "semantic-warning", "value": map[string]string{"light": "#8A4F08", "dark": "#FCD34D"}, "usage": "警示与待处理语义色"},
				{"name": "semantic-danger", "value": map[string]string{"light": "#A8251E", "dark": "#FCA5A5"}, "usage": "错误与危险操作语义色"},
			},
		},
		"type": map[string]any{
			"families": map[string]string{
				"sans": `"Inter", -apple-system, BlinkMacSystemFont, "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", sans-serif`,
				"mono": `"JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, Consolas, monospace`,
			},
			"groups": []map[string]any{
				{
					"name":   "核心层级",
					"family": "sans",
					"styles": []map[string]any{
						{"name": "display", "fontSize": "36px", "lineHeight": "44px", "fontWeight": 700, "usage": "大屏看板与封面主标题"},
						{"name": "h1", "fontSize": "28px", "lineHeight": "36px", "fontWeight": 700, "usage": "一级页面标题"},
						{"name": "h2", "fontSize": "20px", "lineHeight": "28px", "fontWeight": 600, "usage": "二级模块标题"},
						{"name": "body", "fontSize": "14px", "lineHeight": "22px", "fontWeight": 400, "usage": "标准正文与表单文字"},
						{"name": "caption", "fontSize": "12px", "lineHeight": "18px", "fontWeight": 500, "usage": "徽章、表头与辅助注释"},
					},
				},
			},
		},
		"spacing": map[string]any{
			"tokens": []map[string]any{
				{"name": "space-1", "value": "4px", "usage": "紧凑图标与文字间距"},
				{"name": "space-2", "value": "8px", "usage": "基础内边距单元"},
				{"name": "space-3", "value": "12px", "usage": "表单控件与列表项间距"},
				{"name": "space-4", "value": "16px", "usage": "标准卡片内边距"},
				{"name": "space-6", "value": "24px", "usage": "区块分组间距"},
				{"name": "space-8", "value": "32px", "usage": "页面级容器留白"},
			},
		},
		"radius": map[string]any{
			"tokens": []map[string]any{
				{"name": "radius-sm", "value": "6px", "usage": "小徽章与输入框圆角"},
				{"name": "radius-md", "value": "10px", "usage": "按钮与常规控件圆角"},
				{"name": "radius-lg", "value": "14px", "usage": "卡片与弹窗外框圆角"},
				{"name": "radius-pill", "value": "999px", "usage": "胶囊状态标签"},
			},
		},
		"shadow": map[string]any{
			"tokens": []map[string]any{
				{"name": "shadow-sm", "value": "0 1px 3px rgba(16, 20, 28, 0.07)", "usage": "轻量卡片悬浮投影"},
				{"name": "shadow-md", "value": "0 8px 24px rgba(16, 20, 28, 0.10)", "usage": "浮层下拉菜单投影"},
			},
		},
	}
	tokensBytes, err := json.MarshalIndent(tokensDoc, "", "  ")
	if err != nil {
		return err
	}

	readmeContent := fmt.Sprintf("# %s\n\n本目录维护品牌与产品的统一设计令牌（Design Tokens）、无障碍对比度基线与组件规范。\n\n## 设计原则\n\n1. **高对比度与可读性**：正文与主按钮对比度默认满足 WCAG 2.1 AA/AAA 标准，数字统一启用等宽对齐（`tabular-nums`）。\n2. **克制的表面层级**：通过清晰的 1px 描边与三级表面明度建立秩序，支持浅色（Light）与深色（Dark）双主题无缝切换。\n", title)

	buttonPreview := `<div class="ds-demo-row" style="display:flex;gap:12px;align-items:center;padding:16px;background:var(--surface);color:var(--ink);border-radius:var(--radius-lg);">
  <button style="background:var(--brand-primary);color:var(--brand-on-primary);border:0;padding:8px 16px;border-radius:var(--radius-md);font-weight:600;cursor:pointer;">主操作按钮</button>
  <button style="background:var(--surface-subtle);color:var(--ink);border:1px solid var(--border);padding:8px 16px;border-radius:var(--radius-md);font-weight:600;cursor:pointer;">次级按钮</button>
</div>
`
	buttonReadme := "# Button 按钮组件\n\n承载核心主操作（Primary）、次级操作（Secondary）与危险确认（Danger）。\n"

	seedFiles := map[string]string{
		"design-system.json":             string(dsBytes) + "\n",
		"tokens.json":                    string(tokensBytes) + "\n",
		"README.md":                      readmeContent,
		"components/Button/preview.html": buttonPreview,
		"components/Button/README.md":    buttonReadme,
	}

	compiled, err := CompileDesignSystem(seedFiles, ns)
	if err != nil {
		return err
	}
	for k, v := range compiled {
		if v != nil {
			seedFiles[k] = *v
		}
	}

	projDir := filepath.Join(absRoot, "project")
	keys := make([]string, 0, len(seedFiles))
	for k := range seedFiles {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		dst := filepath.Join(projDir, filepath.FromSlash(rel))
		if _, statErr := os.Stat(dst); statErr == nil {
			continue
		}
		if err := writeFileAtomic(dst, []byte(seedFiles[rel]), 0o644); err != nil {
			return err
		}
	}
	return nil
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

// Check validates `design-system.json`, `tokens.json` syntax, and `/_blob/<id>` asset references.
func Check(files map[string]string, blobIDs []string, allPaths []string) []Finding {
	norm := normalizeInnerFiles(files)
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
	_ = allPaths

	var findings []Finding

	// 1. Validate project/design-system.json
	dsRaw, hasDS := norm["design-system.json"]
	if !hasDS {
		findings = append(findings, Finding{
			File:    MarkerRelPath,
			Level:   "error",
			Message: "缺少 project/design-system.json 设计系统索引文件。",
		})
	} else if strings.TrimSpace(dsRaw) == "" {
		findings = append(findings, Finding{
			File:    MarkerRelPath,
			Level:   "error",
			Message: "project/design-system.json 内容为空。",
		})
	} else {
		var dsObj map[string]any
		if err := json.Unmarshal([]byte(dsRaw), &dsObj); err != nil {
			findings = append(findings, Finding{
				File:    MarkerRelPath,
				Level:   "error",
				Message: fmt.Sprintf("project/design-system.json JSON 语法错误：%v", err),
			})
		} else {
			// Check assetGroups.<group>.files.<name>.blob references
			if agMap, ok := dsObj["assetGroups"].(map[string]any); ok {
				grpNames := make([]string, 0, len(agMap))
				for g := range agMap {
					grpNames = append(grpNames, g)
				}
				sort.Strings(grpNames)
				for _, g := range grpNames {
					grp, _ := agMap[g].(map[string]any)
					fMap, _ := grp["files"].(map[string]any)
					for fName, entryRaw := range fMap {
						entry, _ := entryRaw.(map[string]any)
						if blobID, _ := entry["blob"].(string); strings.TrimSpace(blobID) != "" {
							cleanID := normalizeBlobRefID(blobID)
							if !blobSet[cleanID] {
								findings = append(findings, Finding{
									File:    MarkerRelPath,
									Level:   "error",
									Message: fmt.Sprintf("素材分组「%s」中的文件 %q 引用了不存在的 blob %q。", g, fName, cleanID),
								})
							}
						}
					}
				}
			}
		}
	}

	// 2. Validate project/tokens.json
	tokRaw, hasTok := norm["tokens.json"]
	if !hasTok {
		findings = append(findings, Finding{
			File:    "project/tokens.json",
			Level:   "warning",
			Message: "尚未创建 project/tokens.json 设计令牌文件。",
		})
	} else if strings.TrimSpace(tokRaw) == "" {
		findings = append(findings, Finding{
			File:    "project/tokens.json",
			Level:   "error",
			Message: "project/tokens.json 内容为空。",
		})
	} else {
		var tokObj map[string]any
		if err := json.Unmarshal([]byte(tokRaw), &tokObj); err != nil {
			findings = append(findings, Finding{
				File:    "project/tokens.json",
				Level:   "error",
				Message: fmt.Sprintf("project/tokens.json JSON 语法错误：%v", err),
			})
		}
	}

	// 3. Validate any `/_blob/<id>` references across all text files in `project/`
	sortedKeys := make([]string, 0, len(norm))
	for k := range norm {
		sortedKeys = append(sortedKeys, k)
	}
	sort.Strings(sortedKeys)

	for _, rel := range sortedKeys {
		content := norm[rel]
		if !strings.Contains(content, "/_blob/") {
			continue
		}
		lines := strings.Split(content, "\n")
		seenOnLine := map[string]bool{}
		for idx, line := range lines {
			matches := blobRefRe.FindAllStringSubmatch(line, -1)
			for _, m := range matches {
				id := normalizeBlobRefID(m[1])
				key := fmt.Sprintf("%d:%s", idx+1, id)
				if seenOnLine[key] {
					continue
				}
				seenOnLine[key] = true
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

func normalizeBlobRefID(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "/_blob/")
	s = strings.TrimPrefix(s, "_blob/")
	if dot := strings.IndexByte(s, '.'); dot > 0 {
		s = s[:dot]
	}
	return s
}

// ---------- Pure-Go Design System Compiler ----------

// CompiledToken describes one normalized token emitted into `tokens.css` & `manifest.json`.
type CompiledToken struct {
	Name          string `json:"name"`
	Category      string `json:"category"`
	CSSVar        string `json:"cssVar"`
	NamespacedVar string `json:"namespacedVar,omitempty"`
	Light         string `json:"light"`
	Dark          string `json:"dark,omitempty"`
	Usage         string `json:"usage,omitempty"`
}

// ComponentManifestEntry summarizes one component discovered under `project/components/`.
type ComponentManifestEntry struct {
	Name      string   `json:"name"`
	Slug      string   `json:"slug"`
	DocFile   string   `json:"docFile"`
	Files     []string `json:"files"`
	Preview   string   `json:"preview,omitempty"`
	CSSVars   []string `json:"cssVars,omitempty"`
	Summary   string   `json:"summary,omitempty"`
}

// CompileDesignSystem compiles `tokens.json` (supporting both structured token arrays and
// W3C DTCG nested `$value`/`value` + `$extensions.mode` / `dark` trees) into:
// - `"tokens.css"` (`:root` + `[data-theme="dark"]` overrides, emitting both unprefixed `--<name>` and `--<ns>-<name>`)
// - `"manifest.json"`
// - `"api/<comp>.md"` for every component under `components/`
// - updated `"README.md"` token reference block when `README.md` exists.
func CompileDesignSystem(files map[string]string, fallbackNamespace string) (map[string]*string, error) {
	norm := normalizeInnerFiles(files)

	var dsObj map[string]any
	if dsRaw, ok := norm["design-system.json"]; ok && strings.TrimSpace(dsRaw) != "" {
		if err := json.Unmarshal([]byte(dsRaw), &dsObj); err != nil {
			return nil, fmt.Errorf("invalid design-system.json: %w", err)
		}
	}

	var tokObj map[string]any
	if tokRaw, ok := norm["tokens.json"]; ok && strings.TrimSpace(tokRaw) != "" {
		if err := json.Unmarshal([]byte(tokRaw), &tokObj); err != nil {
			return nil, fmt.Errorf("invalid tokens.json: %w", err)
		}
	}

	title := resolveTitle(tokObj, dsObj, fallbackNamespace)
	ns := resolveNamespace(tokObj, dsObj, fallbackNamespace, title)

	tokens := extractAllTokens(tokObj, ns)
	resolveTokenAliases(tokens, ns)

	tokensCSS := renderTokensCSS(title, ns, tokens)
	components, staleAPIDocs := buildComponentDocs(norm, ns, tokens)
	assetGroups := summarizeAssetGroups(dsObj)
	manifestJSON, err := buildManifestJSON(title, ns, tokObj, tokens, assetGroups, components)
	if err != nil {
		return nil, err
	}

	out := map[string]*string{
		"tokens.css":    strPtr(tokensCSS),
		"manifest.json": strPtr(manifestJSON),
	}

	for _, comp := range components {
		cardMD := renderComponentAPICard(comp, ns)
		out[comp.DocFile] = strPtr(cardMD)
	}
	for _, stalePath := range staleAPIDocs {
		out[stalePath] = nil
	}

	if readmeRaw, hasReadme := norm["README.md"]; hasReadme {
		updated := updateReadmeTokensBlock(readmeRaw, ns, tokens, components)
		out["README.md"] = strPtr(updated)
	}

	return out, nil
}

func strPtr(s string) *string { return &s }

func resolveTitle(tokObj, dsObj map[string]any, fallback string) string {
	for _, candidate := range []any{
		tokObj["title"],
		tokObj["name"],
		dsObj["title"],
		dsObj["name"],
		fallback,
	} {
		if s, ok := candidate.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return "Design System"
}

func resolveNamespace(tokObj, dsObj map[string]any, fallbackNamespace, title string) string {
	for _, candidate := range []any{
		tokObj["namespace"],
		dsObj["namespace"],
		fallbackNamespace,
		tokObj["name"],
		dsObj["title"],
		title,
	} {
		if s, ok := candidate.(string); ok {
			if slug := slugifyNamespace(s); slug != "" {
				return slug
			}
		}
	}
	return "ds"
}

var reservedRootMetaKeys = map[string]bool{
	"$schema":      true,
	"$description": true,
	"description":  true,
	"name":         true,
	"title":        true,
	"namespace":    true,
	"version":      true,
	"v":            true,
	"themes":       true,
	"modes":        true,
	"updatedAt":    true,
	"createdAt":    true,
}

func extractAllTokens(tokObj map[string]any, ns string) []CompiledToken {
	if len(tokObj) == 0 {
		return nil
	}
	var list []CompiledToken
	seenVar := map[string]int{}

	addToken := func(name, category, light, dark, usage string) {
		varSlug := sanitizeVarSegment(name)
		light = strings.TrimSpace(light)
		dark = strings.TrimSpace(dark)
		if varSlug == "" || (light == "" && dark == "") {
			return
		}
		if light == "" {
			light = dark
		}
		if dark == light {
			dark = ""
		}
		cssVar := "--" + varSlug
		nsVar := ""
		if ns != "" {
			if strings.HasPrefix(varSlug, ns+"-") || varSlug == ns {
				nsVar = cssVar
			} else {
				nsVar = "--" + ns + "-" + varSlug
			}
		}
		item := CompiledToken{
			Name:          varSlug,
			Category:      normalizeCategory(category, varSlug, light),
			CSSVar:        cssVar,
			NamespacedVar: nsVar,
			Light:         light,
			Dark:          dark,
			Usage:         strings.TrimSpace(usage),
		}
		if idx, exists := seenVar[cssVar]; exists {
			list[idx] = item
			return
		}
		seenVar[cssVar] = len(list)
		list = append(list, item)
	}

	// Deterministic root key order: standard design categories first, then remaining keys alphabetically.
	priorityOrder := []string{"color", "colors", "type", "typography", "font", "fonts", "spacing", "space", "radius", "radii", "shadow", "shadows", "elevation", "border", "borders", "motion", "zIndex"}
	rootKeys := make([]string, 0, len(tokObj))
	for k := range tokObj {
		if reservedRootMetaKeys[k] {
			continue
		}
		rootKeys = append(rootKeys, k)
	}
	sort.Slice(rootKeys, func(i, j int) bool {
		pi := slices.Index(priorityOrder, rootKeys[i])
		pj := slices.Index(priorityOrder, rootKeys[j])
		if pi >= 0 && pj >= 0 {
			return pi < pj
		}
		if pi >= 0 {
			return true
		}
		if pj >= 0 {
			return false
		}
		return rootKeys[i] < rootKeys[j]
	})

	for _, rootKey := range rootKeys {
		rawVal := tokObj[rootKey]
		catMap, isMap := rawVal.(map[string]any)
		if !isMap {
			// Could be top-level `"tokens": [...]` array
			if rootKey == "tokens" {
				if arr, ok := rawVal.([]any); ok {
					extractStructuredTokenArray(arr, "other", addToken)
				}
			}
			continue
		}

		// Case A: Structured `type` / `typography` section (`families` + `groups[].styles[]` + optional `tokens[]`)
		if rootKey == "type" || rootKey == "typography" {
			handledStructuredType := false
			if famMap, ok := catMap["families"].(map[string]any); ok {
				handledStructuredType = true
				famKeys := sortedMapKeys(famMap)
				for _, fk := range famKeys {
					if fv := scalarToString(famMap[fk]); fv != "" {
						tokName := fk
						if !strings.HasPrefix(strings.ToLower(fk), "font-") {
							tokName = "font-" + fk
						}
						addToken(tokName, "typography", fv, "", "字体族 "+fk)
					}
				}
			}
			if groupsArr, ok := catMap["groups"].([]any); ok {
				handledStructuredType = true
				for _, gRaw := range groupsArr {
					gMap, _ := gRaw.(map[string]any)
					if gMap == nil {
						continue
					}
					stylesArr, _ := gMap["styles"].([]any)
					for _, stRaw := range stylesArr {
						stMap, _ := stRaw.(map[string]any)
						if stMap == nil {
							continue
						}
						stName, _ := stMap["name"].(string)
						stName = sanitizeVarSegment(stName)
						if stName == "" {
							continue
						}
						usage, _ := stMap["usage"].(string)
						if fs := scalarToString(stMap["fontSize"]); fs != "" {
							addToken("type-"+stName+"-size", "typography", fs, "", usage)
						}
						if lh := scalarToString(stMap["lineHeight"]); lh != "" {
							addToken("type-"+stName+"-line-height", "typography", lh, "", usage)
						}
						if fw := scalarToString(stMap["fontWeight"]); fw != "" {
							addToken("type-"+stName+"-weight", "typography", fw, "", usage)
						}
						if ls := scalarToString(stMap["letterSpacing"]); ls != "" {
							addToken("type-"+stName+"-tracking", "typography", ls, "", usage)
						}
					}
				}
			}
			if tokArr, ok := catMap["tokens"].([]any); ok {
				handledStructuredType = true
				extractStructuredTokenArray(tokArr, "typography", addToken)
			}
			if handledStructuredType {
				continue
			}
		}

		// Case B: Structured `{ "tokens": [ { "name": "...", "value": ... } ] }` category (as in SKILL.md & oabridge_test.go!)
		if tokArr, hasTokensArr := catMap["tokens"].([]any); hasTokensArr {
			extractStructuredTokenArray(tokArr, rootKey, addToken)
			continue
		}

		// Case C: DTCG leaf token directly at top level (e.g. `{ "surface": { "$value": "#fff" } }`)
		if isLeafTokenObject(catMap) {
			light, dark, typ, usage := parseLeafTokenObject(catMap, "")
			cat := typ
			if cat == "" {
				cat = rootKey
			}
			addToken(rootKey, cat, light, dark, usage)
			continue
		}

		// Case D: Nested DTCG / hierarchical object groups (e.g. `color.brand.primary.$value`)
		walkNestedTokenTree(catMap, []string{rootKey}, rootKey, addToken)
	}

	return list
}

func extractStructuredTokenArray(arr []any, category string, addToken func(name, category, light, dark, usage string)) {
	for _, itemRaw := range arr {
		m, ok := itemRaw.(map[string]any)
		if !ok || m == nil {
			continue
		}
		name, _ := m["name"].(string)
		if strings.TrimSpace(name) == "" {
			name, _ = m["id"].(string)
		}
		if strings.TrimSpace(name) == "" {
			continue
		}
		light, dark, typ, usage := parseLeafTokenObject(m, category)
		cat := category
		if typ != "" && (cat == "" || cat == "other") {
			cat = typ
		}
		addToken(name, cat, light, dark, usage)
	}
}

func walkNestedTokenTree(node map[string]any, pathSegs []string, inheritedType string, addToken func(name, category, light, dark, usage string)) {
	if typ, ok := node["$type"].(string); ok && strings.TrimSpace(typ) != "" {
		inheritedType = strings.TrimSpace(typ)
	} else if typ, ok := node["type"].(string); ok && strings.TrimSpace(typ) != "" && !isLeafTokenObject(node) {
		inheritedType = strings.TrimSpace(typ)
	}

	keys := sortedMapKeys(node)
	for _, k := range keys {
		if strings.HasPrefix(k, "$") || k == "themes" || k == "modes" || k == "description" {
			continue
		}
		child := node[k]
		switch cv := child.(type) {
		case map[string]any:
			nextPath := append(append([]string{}, pathSegs...), k)
			if isLeafTokenObject(cv) {
				light, dark, typ, usage := parseLeafTokenObject(cv, inheritedType)
				cat := typ
				if cat == "" {
					cat = inheritedType
				}
				addToken(strings.Join(nextPath, "-"), cat, light, dark, usage)
			} else if tokArr, hasArr := cv["tokens"].([]any); hasArr {
				extractStructuredTokenArray(tokArr, strings.Join(nextPath, "-"), addToken)
			} else {
				walkNestedTokenTree(cv, nextPath, inheritedType, addToken)
			}
		case string, float64, bool, int:
			// Simple key-value leaf inside a token group (e.g. `"sm": "6px"`)
			valStr := scalarToString(cv)
			if valStr != "" {
				nextPath := append(append([]string{}, pathSegs...), k)
				addToken(strings.Join(nextPath, "-"), inheritedType, valStr, "", "")
			}
		}
	}
}

func isLeafTokenObject(m map[string]any) bool {
	if m == nil {
		return false
	}
	if _, hasDTCG := m["$value"]; hasDTCG {
		return true
	}
	if v, hasVal := m["value"]; hasVal {
		switch vm := v.(type) {
		case string, float64, bool, int, []any:
			return true
		case map[string]any:
			// Distinguish `{ "value": { "light": "#fff", "dark": "#000" } }` from a nested group named `value` containing `$value` children
			if _, nestedDTCG := vm["$value"]; !nestedDTCG {
				if hasModeLikeKeys(vm) || isCompositeTypographyOrShadowValue(vm) {
					return true
				}
			}
		}
	}
	return false
}

func hasModeLikeKeys(m map[string]any) bool {
	for _, k := range []string{"light", "dark", "default", "day", "night", "paper", "softdark"} {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func isCompositeTypographyOrShadowValue(m map[string]any) bool {
	for _, k := range []string{"fontFamily", "fontSize", "offsetX", "blur", "color", "hex"} {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func parseLeafTokenObject(m map[string]any, inheritedType string) (light, dark, typ, usage string) {
	if t, ok := m["$type"].(string); ok && strings.TrimSpace(t) != "" {
		typ = strings.TrimSpace(t)
	} else if t, ok := m["type"].(string); ok && strings.TrimSpace(t) != "" {
		typ = strings.TrimSpace(t)
	} else {
		typ = inheritedType
	}

	for _, uk := range []string{"usage", "$description", "description", "comment"} {
		if u, ok := m[uk].(string); ok && strings.TrimSpace(u) != "" {
			usage = strings.TrimSpace(u)
			break
		}
	}

	rawVal, hasVal := m["$value"]
	if !hasVal {
		rawVal = m["value"]
	}

	switch rv := rawVal.(type) {
	case map[string]any:
		if hasModeLikeKeys(rv) {
			light = firstNonEmptyScalar(rv, "light", "default", "day", "paper")
			dark = firstNonEmptyScalar(rv, "dark", "night", "softdark")
			if light == "" && dark != "" {
				light = dark
			}
		} else {
			light = compositeValueToCSS(rv, typ)
		}
	default:
		light = scalarToString(rawVal)
	}

	// Check sibling `dark` / `$dark` or DTCG `$extensions.mode.dark`
	if dark == "" {
		for _, dk := range []string{"dark", "$dark", "darkValue"} {
			if dv := scalarToString(m[dk]); dv != "" {
				dark = dv
				break
			}
		}
	}
	if dark == "" {
		if ext, ok := m["$extensions"].(map[string]any); ok {
			for _, modeKey := range []string{"mode", "modes", "com.agentlite.mode", "theme", "themes"} {
				if modeMap, ok := ext[modeKey].(map[string]any); ok {
					if light == "" {
						light = firstNonEmptyScalar(modeMap, "light", "default")
					}
					if dv := firstNonEmptyScalar(modeMap, "dark", "softdark", "night"); dv != "" {
						dark = dv
						break
					}
				}
			}
		}
	}
	if dark == "" {
		if modesMap, ok := m["modes"].(map[string]any); ok {
			if dv := firstNonEmptyScalar(modesMap, "dark", "softdark", "night"); dv != "" {
				dark = dv
			}
		}
	}

	return light, dark, typ, usage
}

func firstNonEmptyScalar(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s := scalarToString(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func compositeValueToCSS(m map[string]any, typ string) string {
	if hex, ok := m["hex"].(string); ok && strings.TrimSpace(hex) != "" {
		return strings.TrimSpace(hex)
	}
	// DTCG shadow object: { offsetX, offsetY, blur, spread, color }
	if strings.Contains(strings.ToLower(typ), "shadow") || m["blur"] != nil || m["offsetY"] != nil {
		ox := defaultStr(scalarToString(m["offsetX"]), "0px")
		oy := defaultStr(scalarToString(m["offsetY"]), "4px")
		blur := defaultStr(scalarToString(m["blur"]), "12px")
		spread := scalarToString(m["spread"])
		col := defaultStr(scalarToString(m["color"]), "rgba(0,0,0,0.12)")
		if spread != "" && spread != "0" && spread != "0px" {
			return fmt.Sprintf("%s %s %s %s %s", ox, oy, blur, spread, col)
		}
		return fmt.Sprintf("%s %s %s %s", ox, oy, blur, col)
	}
	// DTCG border object: { width, style, color }
	if m["width"] != nil && m["color"] != nil {
		w := defaultStr(scalarToString(m["width"]), "1px")
		st := defaultStr(scalarToString(m["style"]), "solid")
		c := scalarToString(m["color"])
		return fmt.Sprintf("%s %s %s", w, st, c)
	}
	// DTCG typography object
	if m["fontSize"] != nil {
		fw := scalarToString(m["fontWeight"])
		fs := scalarToString(m["fontSize"])
		lh := scalarToString(m["lineHeight"])
		ff := scalarToString(m["fontFamily"])
		sizePart := fs
		if lh != "" {
			sizePart = fs + "/" + lh
		}
		return strings.TrimSpace(strings.Join([]string{fw, sizePart, ff}, " "))
	}
	return ""
}

func defaultStr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func scalarToString(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(val)
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case bool:
		if val {
			return "true"
		}
		return "false"
	case []any:
		parts := make([]string, 0, len(val))
		for _, item := range val {
			if s := scalarToString(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	case map[string]any:
		return compositeValueToCSS(val, "")
	default:
		return fmt.Sprintf("%v", val)
	}
}

func normalizeCategory(rawCat, name, val string) string {
	c := strings.ToLower(strings.TrimSpace(rawCat))
	switch {
	case strings.HasPrefix(c, "color"):
		return "color"
	case strings.HasPrefix(c, "type") || strings.HasPrefix(c, "typo") || strings.HasPrefix(c, "font"):
		return "typography"
	case strings.HasPrefix(c, "spac") || c == "dimension":
		if strings.Contains(name, "radius") || strings.Contains(name, "round") {
			return "radius"
		}
		return "spacing"
	case strings.HasPrefix(c, "radi"):
		return "radius"
	case strings.HasPrefix(c, "shadow") || strings.HasPrefix(c, "elev"):
		return "shadow"
	}
	// Infer from name / value when category is generic
	lowerName := strings.ToLower(name)
	lowerVal := strings.ToLower(strings.TrimSpace(val))
	switch {
	case strings.HasPrefix(lowerVal, "#") || strings.HasPrefix(lowerVal, "rgb(") || strings.HasPrefix(lowerVal, "rgba(") || strings.HasPrefix(lowerVal, "hsl(") || strings.HasPrefix(lowerVal, "oklch("):
		return "color"
	case strings.Contains(lowerName, "font") || strings.Contains(lowerName, "type-"):
		return "typography"
	case strings.Contains(lowerName, "radius") || strings.Contains(lowerName, "corner"):
		return "radius"
	case strings.Contains(lowerName, "shadow") || strings.Contains(lowerName, "elevation"):
		return "shadow"
	case strings.Contains(lowerName, "space") || strings.Contains(lowerName, "gap") || strings.Contains(lowerName, "pad"):
		return "spacing"
	default:
		return "other"
	}
}

func resolveTokenAliases(tokens []CompiledToken, ns string) {
	known := make(map[string]string, len(tokens)*2)
	for _, t := range tokens {
		known[t.Name] = t.CSSVar
	}
	rewrite := func(raw string) string {
		m := dtcgAliasRe.FindStringSubmatch(strings.TrimSpace(raw))
		if m == nil {
			return raw
		}
		slug := sanitizeVarSegment(m[1])
		if cssVar, ok := known[slug]; ok {
			return "var(" + cssVar + ")"
		}
		if ns != "" {
			return "var(--" + ns + "-" + slug + ", var(--" + slug + "))"
		}
		return "var(--" + slug + ")"
	}
	for i := range tokens {
		tokens[i].Light = rewrite(tokens[i].Light)
		if tokens[i].Dark != "" {
			tokens[i].Dark = rewrite(tokens[i].Dark)
		}
	}
}

func renderTokensCSS(title, ns string, tokens []CompiledToken) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("/* %s — Design System Tokens (namespace: %s) */\n", title, ns))
	b.WriteString("/* Generated by Agent Lite Pure-Go Design System Compiler */\n\n")

	b.WriteString(":root,\n:root[data-theme=\"light\"] {\n")
	for _, t := range tokens {
		b.WriteString(fmt.Sprintf("  %s: %s;\n", t.CSSVar, t.Light))
	}
	if ns != "" {
		hasDistinctNS := false
		for _, t := range tokens {
			if t.NamespacedVar != "" && t.NamespacedVar != t.CSSVar {
				if !hasDistinctNS {
					b.WriteString(fmt.Sprintf("\n  /* Namespaced variables (--%s-*) */\n", ns))
					hasDistinctNS = true
				}
				b.WriteString(fmt.Sprintf("  %s: %s;\n", t.NamespacedVar, t.Light))
			}
		}
	}
	b.WriteString("}\n")

	var darkTokens []CompiledToken
	for _, t := range tokens {
		if t.Dark != "" {
			darkTokens = append(darkTokens, t)
		}
	}
	if len(darkTokens) > 0 {
		writeDarkDecls := func(indent string) {
			for _, t := range darkTokens {
				b.WriteString(fmt.Sprintf("%s%s: %s;\n", indent, t.CSSVar, t.Dark))
			}
			for _, t := range darkTokens {
				if t.NamespacedVar != "" && t.NamespacedVar != t.CSSVar {
					b.WriteString(fmt.Sprintf("%s%s: %s;\n", indent, t.NamespacedVar, t.Dark))
				}
			}
		}

		b.WriteString("\n[data-theme=\"dark\"],\n:root[data-mode=\"dark\"],\n.dark {\n")
		writeDarkDecls("  ")
		b.WriteString("}\n")

		b.WriteString("\n@media (prefers-color-scheme: dark) {\n  :root:not([data-theme=\"light\"]):not([data-mode=\"light\"]) {\n")
		writeDarkDecls("    ")
		b.WriteString("  }\n}\n")
	}

	return b.String()
}

var cssVarRefRe = regexp.MustCompile(`var\(\s*(--[a-zA-Z0-9_-]+)`)

func buildComponentDocs(norm map[string]string, ns string, tokens []CompiledToken) ([]ComponentManifestEntry, []string) {
	byComp := map[string][]string{}
	existingAPIDocs := map[string]bool{}

	for rel := range norm {
		if strings.HasPrefix(rel, "api/") && strings.HasSuffix(strings.ToLower(rel), ".md") {
			existingAPIDocs[rel] = true
		}
		if !strings.HasPrefix(rel, "components/") {
			continue
		}
		rest := strings.TrimPrefix(rel, "components/")
		if rest == "" {
			continue
		}
		parts := strings.Split(rest, "/")
		var compName string
		if len(parts) == 1 {
			ext := path.Ext(parts[0])
			compName = strings.TrimSuffix(parts[0], ext)
		} else {
			compName = parts[0]
		}
		compName = strings.TrimSpace(compName)
		if compName == "" || strings.HasPrefix(compName, ".") {
			continue
		}
		byComp[compName] = append(byComp[compName], rel)
	}

	compNames := make([]string, 0, len(byComp))
	for name := range byComp {
		compNames = append(compNames, name)
	}
	sort.Strings(compNames)

	tokenSet := make(map[string]bool, len(tokens)*2)
	for _, t := range tokens {
		tokenSet[t.CSSVar] = true
		if t.NamespacedVar != "" {
			tokenSet[t.NamespacedVar] = true
		}
	}

	activeDocs := map[string]bool{}
	components := make([]ComponentManifestEntry, 0, len(compNames))
	for _, name := range compNames {
		cFiles := byComp[name]
		sort.Strings(cFiles)
		slug := sanitizeVarSegment(name)
		if slug == "" {
			slug = name
		}
		docFile := "api/" + name + ".md"
		activeDocs[docFile] = true

		var previewPath, summary string
		usedVarsMap := map[string]bool{}
		for _, f := range cFiles {
			lower := strings.ToLower(f)
			content := norm[f]
			if strings.HasSuffix(lower, ".html") || strings.HasSuffix(lower, ".htm") {
				if previewPath == "" || strings.HasSuffix(lower, "preview.html") {
					previewPath = f
				}
			}
			if strings.HasSuffix(lower, "readme.md") || strings.HasSuffix(lower, ".md") {
				summary = extractFirstParagraph(content)
			}
			for _, m := range cssVarRefRe.FindAllStringSubmatch(content, -1) {
				usedVarsMap[m[1]] = true
			}
		}
		usedVars := make([]string, 0, len(usedVarsMap))
		for v := range usedVarsMap {
			if len(tokenSet) == 0 || tokenSet[v] || strings.HasPrefix(v, "--") {
				usedVars = append(usedVars, v)
			}
		}
		sort.Strings(usedVars)

		components = append(components, ComponentManifestEntry{
			Name:    name,
			Slug:    slug,
			DocFile: docFile,
			Files:   cFiles,
			Preview: previewPath,
			CSSVars: usedVars,
			Summary: summary,
		})
	}

	var stale []string
	for oldDoc := range existingAPIDocs {
		if !activeDocs[oldDoc] {
			stale = append(stale, oldDoc)
		}
	}
	sort.Strings(stale)
	return components, stale
}

func extractFirstParagraph(md string) string {
	for _, line := range strings.Split(md, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "<!--") {
			continue
		}
		return t
	}
	return ""
}

func renderComponentAPICard(comp ComponentManifestEntry, ns string) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# %s Component API\n\n", comp.Name))
	if comp.Summary != "" {
		b.WriteString(comp.Summary + "\n\n")
	}
	b.WriteString("## 引入方式\n\n```html\n")
	b.WriteString(fmt.Sprintf("<link rel=\"stylesheet\" href=\"./ds/%s/tokens.css\">\n", ns))
	b.WriteString("```\n\n")

	b.WriteString("## 组件源文件\n\n")
	for _, f := range comp.Files {
		b.WriteString(fmt.Sprintf("- `project/%s`\n", f))
	}
	if len(comp.CSSVars) > 0 {
		b.WriteString("\n## 依赖的设计令牌 (CSS Variables)\n\n")
		for _, v := range comp.CSSVars {
			b.WriteString(fmt.Sprintf("- `%s`\n", v))
		}
	}
	return b.String()
}

func summarizeAssetGroups(dsObj map[string]any) []map[string]any {
	if dsObj == nil {
		return []map[string]any{}
	}
	agMap, _ := dsObj["assetGroups"].(map[string]any)
	if len(agMap) == 0 {
		return []map[string]any{}
	}
	names := sortedMapKeys(agMap)
	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		grp, _ := agMap[name].(map[string]any)
		filesMap, _ := grp["files"].(map[string]any)
		fileNames := sortedMapKeys(filesMap)
		assets := make([]map[string]any, 0, len(fileNames))
		for _, fn := range fileNames {
			entry, _ := filesMap[fn].(map[string]any)
			blobID, _ := entry["blob"].(string)
			ct, _ := entry["contentType"].(string)
			assets = append(assets, map[string]any{
				"name":        fn,
				"blob":        blobID,
				"url":         "/_blob/" + blobID,
				"contentType": ct,
			})
		}
		out = append(out, map[string]any{
			"name":   name,
			"count":  len(assets),
			"assets": assets,
		})
	}
	return out
}

func buildManifestJSON(title, ns string, tokObj map[string]any, tokens []CompiledToken, assetGroups []map[string]any, components []ComponentManifestEntry) (string, error) {
	counts := map[string]int{
		"total":         len(tokens),
		"color":         0,
		"typography":    0,
		"spacing":       0,
		"radius":        0,
		"shadow":        0,
		"other":         0,
		"darkOverrides": 0,
	}
	cssVars := make([]string, 0, len(tokens))
	nsVars := make([]string, 0, len(tokens))
	for _, t := range tokens {
		counts[t.Category]++
		if t.Dark != "" {
			counts["darkOverrides"]++
		}
		cssVars = append(cssVars, t.CSSVar)
		if t.NamespacedVar != "" {
			nsVars = append(nsVars, t.NamespacedVar)
		}
	}

	ver := 1
	if tokObj != nil {
		if vf, ok := tokObj["version"].(float64); ok && int(vf) > 0 {
			ver = int(vf)
		}
	}

	manifest := map[string]any{
		"v":                   1,
		"title":               title,
		"namespace":           ns,
		"version":             ver,
		"tokenCounts":         counts,
		"cssVariables":        cssVars,
		"namespacedVariables": nsVars,
		"tokens":              tokens,
		"assetGroups":         assetGroups,
		"components":          components,
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw) + "\n", nil
}

func updateReadmeTokensBlock(readmeRaw, ns string, tokens []CompiledToken, components []ComponentManifestEntry) string {
	var blk strings.Builder
	blk.WriteString(readmeBeginMarker + "\n")
	blk.WriteString("## 自动生成的令牌索引 (`tokens.css`)\n\n")
	blk.WriteString(fmt.Sprintf("引入样式：`<link rel=\"stylesheet\" href=\"./ds/%s/tokens.css\">`\n\n", ns))
	if len(tokens) > 0 {
		blk.WriteString("| CSS 变量 | 命名空间别名 | 默认值 (Light) | 深色模式 (Dark) | 用途说明 |\n")
		blk.WriteString("| --- | --- | --- | --- | --- |\n")
		for _, t := range tokens {
			darkCell := "—"
			if t.Dark != "" {
				darkCell = "`" + escapePipe(t.Dark) + "`"
			}
			nsCell := "—"
			if t.NamespacedVar != "" {
				nsCell = "`" + t.NamespacedVar + "`"
			}
			usageCell := escapePipe(t.Usage)
			if usageCell == "" {
				usageCell = t.Category
			}
			blk.WriteString(fmt.Sprintf("| `%s` | %s | `%s` | %s | %s |\n",
				t.CSSVar, nsCell, escapePipe(t.Light), darkCell, usageCell))
		}
	}
	if len(components) > 0 {
		blk.WriteString("\n### 组件 API 卡片\n\n")
		for _, c := range components {
			blk.WriteString(fmt.Sprintf("- [%s](./%s)\n", c.Name, c.DocFile))
		}
	}
	blk.WriteString(readmeEndMarker)
	generatedSection := blk.String()

	startIdx := strings.Index(readmeRaw, readmeBeginMarker)
	endIdx := strings.Index(readmeRaw, readmeEndMarker)
	if startIdx >= 0 && endIdx > startIdx {
		afterEnd := endIdx + len(readmeEndMarker)
		return readmeRaw[:startIdx] + generatedSection + readmeRaw[afterEnd:]
	}
	trimmed := strings.TrimRight(readmeRaw, "\n")
	return trimmed + "\n\n" + generatedSection + "\n"
}

func escapePipe(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
