// Package designcore implements Agent Lite's pure-Go Design infinite artboard
// scaffolder, validator, backward-compatible DCLogic runtime shim, and
// self-owned Multi-Artboard & Interactive Prototype Studio web UI.
package designcore

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// MarkerRelPath is the studio artifact detection marker for Design projects.
const MarkerRelPath = "project/canvas.json"

//go:embed design_ui/index.html
var embeddedEditorHTML string

//go:embed support.js
var embeddedSupportJS []byte

// EditorHTML returns the self-owned Chinese Infinite Multi-Artboard & Prototype Studio HTML.
func EditorHTML() string {
	return composedEditorHTML
}

// SupportJS returns a fresh byte slice of the lightweight backward-compatible support.js shim.
func SupportJS() []byte {
	out := make([]byte, len(embeddedSupportJS))
	copy(out, embeddedSupportJS)
	return out
}

// Finding represents a validation error, warning, or informational notice on a Design project.
type Finding struct {
	File    string `json:"file"`
	Level   string `json:"level"` // "error" | "warning" | "info"
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

// Scaffold initializes a clean, standard HTML5/CSS3/JS multi-artboard Design project
// under `<absRoot>/project/` (`canvas.json`, Desktop `Main.html`, and Mobile `Mobile.html`).
func Scaffold(absRoot, title string) error {
	if strings.TrimSpace(absRoot) == "" {
		return fmt.Errorf("designcore: root path is required")
	}
	root, err := filepath.Abs(absRoot)
	if err != nil {
		return err
	}
	projDir := filepath.Join(root, "project")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		return err
	}

	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		base := filepath.Base(root)
		if base == "" || base == "." || base == string(filepath.Separator) {
			cleanTitle = "产品交互原型画布"
		} else {
			cleanTitle = base
		}
	}

	nowISO := time.Now().UTC().Format(time.RFC3339)
	canvasDoc := map[string]any{
		"v": 3,
		"createdOnFiles": map[string]any{
			"v":  1,
			"at": nowISO,
		},
		"title": cleanTitle,
		"launch": map[string]any{
			"view": "canvas",
		},
		"pages": []any{},
		"boards": map[string]any{
			"Main.html": map[string]any{
				"x":              0,
				"y":              0,
				"w":              1280,
				"h":              800,
				"title":          "桌面端工作台 · 1280×800",
				"device":         "desktop",
				"is_interactive": true,
			},
			"Mobile.html": map[string]any{
				"x":              1360,
				"y":              0,
				"w":              390,
				"h":              844,
				"title":          "移动端伴侣视图 · 390×844",
				"device":         "mobile",
				"is_interactive": true,
			},
		},
		"order": []string{"Main.html", "Mobile.html"},
		"notes": map[string]any{
			"note_welcome": map[string]any{
				"id":    "note_welcome",
				"x":     0,
				"y":     -148,
				"w":     460,
				"h":     104,
				"color": "yellow",
				"text":  "画板原生支持 100% 标准 HTML5 / CSS3 / JS。顶部切换「点选元素」「红笔圈画」或「▷ 交互试玩」，在评论里 @Agent 即可让它按意见修改。",
			},
		},
		"designSystems": []any{},
	}

	canvasBytes, err := json.MarshalIndent(canvasDoc, "", "  ")
	if err != nil {
		return err
	}
	canvasBytes = append(canvasBytes, '\n')

	starterFiles := []struct {
		name string
		data []byte
	}{
		{name: "canvas.json", data: canvasBytes},
		{name: "Main.html", data: []byte(buildStarterDesktopHTML(cleanTitle))},
		{name: "Mobile.html", data: []byte(buildStarterMobileHTML(cleanTitle))},
	}

	for _, sf := range starterFiles {
		dst := filepath.Join(projDir, sf.name)
		if _, statErr := os.Stat(dst); statErr == nil {
			continue
		}
		if err := writeAtomic(dst, sf.data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func writeAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".designcore-tmp-*")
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

var (
	reBlobHex32    = regexp.MustCompile(`/_blob/([0-9a-fA-F]{32})`)
	reBlobAttrRef  = regexp.MustCompile(`(?:src|href)\s*=\s*["']/_blob/([^"'?#\s]+)["']`)
	reBlobCSSRef   = regexp.MustCompile(`url\(\s*["']?/_blob/([^"')?#\s]+)["']?\s*\)`)
	reXDcOpenTag   = regexp.MustCompile(`(?i)<x-dc(?:\s[^>]*)?>`)
	reXDcCloseTag  = regexp.MustCompile(`(?i)</x-dc\s*>`)
	reDcScriptOpen = regexp.MustCompile(`(?is)<script\b[^>]*\bdata-dc-script\b[^>]*>`)
	reDataPropsSQ  = regexp.MustCompile(`(?is)\bdata-props\s*=\s*'([^']*)'`)
	reDataPropsDQ  = regexp.MustCompile(`(?is)\bdata-props\s*=\s*"([^"]*)"`)
)

// Check validates a Design project's `canvas.json`, referenced artboard HTML files,
// `/_blob/<32-hex>` references, and optional legacy `<x-dc>`/`data-dc-script` blocks.
// Standard HTML5/CSS3/JS artboards (`.html` or `.dc.html`) require zero `<x-dc>` or `DCLogic` boilerplate.
func Check(files map[string]string, blobIDs []string, allPaths []string) []Finding {
	findings := []Finding{}
	seenFinding := map[string]bool{}
	addFinding := func(file, level, msg string, line int) {
		key := fmt.Sprintf("%s|%s|%d|%s", file, level, line, msg)
		if seenFinding[key] {
			return
		}
		seenFinding[key] = true
		findings = append(findings, Finding{
			File:    file,
			Level:   level,
			Message: msg,
			Line:    line,
		})
	}

	normFiles := make(map[string]string, len(files))
	for rawKey, content := range files {
		rel := normalizeProjectInnerPath(rawKey)
		if rel == "" {
			continue
		}
		normFiles[rel] = content
	}

	knownPaths := make(map[string]bool, len(normFiles)+len(allPaths))
	for rel := range normFiles {
		knownPaths[rel] = true
	}
	for _, p := range allPaths {
		if rel := normalizeProjectInnerPath(p); rel != "" {
			knownPaths[rel] = true
		}
	}

	blobSet := make(map[string]bool, len(blobIDs))
	for _, id := range blobIDs {
		clean := strings.ToLower(strings.TrimSpace(id))
		if clean != "" {
			blobSet[clean] = true
		}
	}

	canvasRaw, hasCanvas := normFiles["canvas.json"]
	if !hasCanvas || strings.TrimSpace(canvasRaw) == "" {
		addFinding("project/canvas.json", "error", "缺少 project/canvas.json 画布配置文件。", 0)
		return findings
	}

	var canvasObj map[string]any
	if err := json.Unmarshal([]byte(canvasRaw), &canvasObj); err != nil || canvasObj == nil {
		addFinding("project/canvas.json", "error", "project/canvas.json 不是合法的 JSON 对象。", 1)
		return findings
	}

	type boardRef struct {
		id   string
		file string
	}
	var boardRefs []boardRef
	boardKeyMap := map[string]string{} // board ID/key -> inner file path
	boardFileSeen := map[string]bool{}

	registerBoard := func(id, rawFile string) {
		rawFile = strings.TrimSpace(rawFile)
		if rawFile == "" {
			addFinding("project/canvas.json", "error", fmt.Sprintf("画板 %q 缺少有效的文件路径。", id), 0)
			return
		}
		if strings.Contains(rawFile, "\\") || hasDotDotSegment(rawFile) {
			addFinding("project/canvas.json", "error", fmt.Sprintf("画板文件路径 %q 非法（禁止包含 .. 或反斜杠）。", rawFile), 0)
			return
		}
		cleanFile := normalizeProjectInnerPath(rawFile)
		if cleanFile == "" || cleanFile == "canvas.json" {
			addFinding("project/canvas.json", "error", fmt.Sprintf("画板文件路径 %q 无效。", rawFile), 0)
			return
		}
		boardKeyMap[id] = cleanFile
		boardKeyMap[cleanFile] = cleanFile
		if !boardFileSeen[cleanFile] {
			boardFileSeen[cleanFile] = true
			boardRefs = append(boardRefs, boardRef{id: id, file: cleanFile})
		}
	}

	rawBoards, hasBoardsField := canvasObj["boards"]
	if !hasBoardsField {
		if alt, hasAlt := canvasObj["artboards"]; hasAlt {
			rawBoards = alt
			hasBoardsField = true
		}
	}

	if hasBoardsField && rawBoards != nil {
		switch bv := rawBoards.(type) {
		case map[string]any:
			keys := make([]string, 0, len(bv))
			for k := range bv {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				entry := bv[k]
				m, ok := entry.(map[string]any)
				if !ok || m == nil {
					addFinding("project/canvas.json", "error", fmt.Sprintf("boards[%q] 必须是 JSON 对象。", k), 0)
					continue
				}
				if w, hasW := asFloat(m["w"]); hasW && w <= 0 {
					addFinding("project/canvas.json", "error", fmt.Sprintf("画板 %q 的宽度 w 必须大于 0。", k), 0)
				}
				if h, hasH := asFloat(m["h"]); hasH && h <= 0 {
					addFinding("project/canvas.json", "error", fmt.Sprintf("画板 %q 的高度 h 必须大于 0。", k), 0)
				}
				fileTarget := firstNonEmptyString(m["file"], m["path"], m["src"])
				if fileTarget == "" {
					fileTarget = k
				}
				registerBoard(k, fileTarget)
			}
		case []any:
			for idx, item := range bv {
				switch iv := item.(type) {
				case string:
					registerBoard(iv, iv)
				case map[string]any:
					if w, hasW := asFloat(iv["w"]); hasW && w <= 0 {
						addFinding("project/canvas.json", "error", fmt.Sprintf("boards[%d] 的宽度 w 必须大于 0。", idx), 0)
					}
					if h, hasH := asFloat(iv["h"]); hasH && h <= 0 {
						addFinding("project/canvas.json", "error", fmt.Sprintf("boards[%d] 的高度 h 必须大于 0。", idx), 0)
					}
					id := firstNonEmptyString(iv["id"], iv["name"], iv["file"], iv["path"], iv["src"], fmt.Sprintf("board_%d", idx+1))
					fileTarget := firstNonEmptyString(iv["file"], iv["path"], iv["src"])
					if fileTarget == "" && strings.HasSuffix(strings.ToLower(id), ".html") {
						fileTarget = id
					}
					registerBoard(id, fileTarget)
				default:
					addFinding("project/canvas.json", "error", fmt.Sprintf("boards[%d] 格式无效。", idx), 0)
				}
			}
		default:
			addFinding("project/canvas.json", "error", "canvas.json 中的 boards 字段必须是对象或数组。", 0)
		}
	}

	if rawOrder, ok := canvasObj["order"].([]any); ok {
		for _, item := range rawOrder {
			ordStr, ok := item.(string)
			if !ok || strings.TrimSpace(ordStr) == "" {
				continue
			}
			ordStr = strings.TrimSpace(ordStr)
			if _, exists := boardKeyMap[ordStr]; exists {
				continue
			}
			cleanOrd := normalizeProjectInnerPath(ordStr)
			if _, exists := boardKeyMap[cleanOrd]; exists {
				continue
			}
			// If `boards` was omitted/empty or `order` points directly to an HTML file, validate it too.
			if len(boardKeyMap) == 0 || strings.HasSuffix(strings.ToLower(cleanOrd), ".html") {
				registerBoard(ordStr, ordStr)
			} else {
				addFinding("project/canvas.json", "error", fmt.Sprintf("order 中引用的画板 %q 未在 boards 中定义。", ordStr), 0)
			}
		}
	}

	// Validate every referenced board HTML file.
	for _, br := range boardRefs {
		projPath := "project/" + br.file
		htmlContent, inText := normFiles[br.file]
		if !inText {
			if knownPaths[br.file] {
				addFinding(projPath, "error", fmt.Sprintf("画板文件 %q 不是可读取的 HTML 文本文件。", br.file), 0)
			} else {
				addFinding("project/canvas.json", "error", fmt.Sprintf("画板文件 %q 不存在。", br.file), 0)
			}
			continue
		}
		if strings.TrimSpace(htmlContent) == "" {
			addFinding(projPath, "error", fmt.Sprintf("画板文件 %q 内容为空。", br.file), 1)
			continue
		}
		checkOptionalLegacyDC(projPath, htmlContent, addFinding)
	}

	// Check `/_blob/` references across canvas.json and all text files in `project/`.
	sortedKeys := make([]string, 0, len(normFiles))
	for k := range normFiles {
		sortedKeys = append(sortedKeys, k)
	}
	sort.Strings(sortedKeys)
	for _, rel := range sortedKeys {
		lower := strings.ToLower(rel)
		if !(strings.HasSuffix(lower, ".html") || strings.HasSuffix(lower, ".css") || strings.HasSuffix(lower, ".json") || strings.HasSuffix(lower, ".svg")) {
			continue
		}
		checkBlobReferences("project/"+rel, normFiles[rel], blobSet, addFinding)
	}

	return findings
}

// checkOptionalLegacyDC validates legacy `<x-dc>` and `data-dc-script` blocks ONLY when
// explicitly used in an artboard file. Standard HTML5 files without `<x-dc>` pass unconditionally.
func checkOptionalLegacyDC(projFile, htmlText string, addFinding func(file, level, msg string, line int)) {
	stripped := stripHTMLCommentsPreserveLines(htmlText)

	openLocs := reXDcOpenTag.FindAllStringIndex(stripped, -1)
	closeLocs := reXDcCloseTag.FindAllStringIndex(stripped, -1)
	if len(openLocs) > 0 || len(closeLocs) > 0 {
		if len(openLocs) != len(closeLocs) {
			line := 1
			if len(openLocs) > 0 {
				line = lineNumberAt(stripped, openLocs[0][0])
			} else if len(closeLocs) > 0 {
				line = lineNumberAt(stripped, closeLocs[0][0])
			}
			addFinding(projFile, "error", "未闭合或不匹配的 <x-dc> 标签（请确保 <x-dc> 与 </x-dc> 成对闭合）。", line)
		} else if len(openLocs) > 0 && closeLocs[0][0] < openLocs[0][0] {
			addFinding(projFile, "error", "</x-dc> 出现在 <x-dc> 之前。", lineNumberAt(stripped, closeLocs[0][0]))
		}
	}

	scriptLocs := reDcScriptOpen.FindAllStringIndex(stripped, -1)
	for _, loc := range scriptLocs {
		openTag := stripped[loc[0]:loc[1]]
		line := lineNumberAt(stripped, loc[0])
		rest := stripped[loc[1]:]
		endIdx := indexCaseInsensitive(rest, "</script>")
		if endIdx < 0 {
			addFinding(projFile, "error", "未闭合的 data-dc-script <script> 标签。", line)
			continue
		}

		// Validate optional `data-props` JSON attribute if present on `<script data-dc-script>`.
		var rawProps string
		var hasProps bool
		if m := reDataPropsSQ.FindStringSubmatch(openTag); len(m) == 2 {
			rawProps = html.UnescapeString(m[1])
			hasProps = true
		} else if m := reDataPropsDQ.FindStringSubmatch(openTag); len(m) == 2 {
			rawProps = html.UnescapeString(m[1])
			hasProps = true
		}
		if hasProps && strings.TrimSpace(rawProps) != "" {
			var propsObj map[string]any
			if err := json.Unmarshal([]byte(rawProps), &propsObj); err != nil || propsObj == nil {
				addFinding(projFile, "error", "data-dc-script 的 data-props 属性不是合法的 JSON 对象。", line)
			}
		}

		scriptBody := strings.TrimSpace(rest[:endIdx])
		if scriptBody == "" || !strings.Contains(scriptBody, "DCLogic") {
			addFinding(projFile, "error", "data-dc-script 脚本缺少有效的 DCLogic 组件类定义。", line)
		}
	}
}

func checkBlobReferences(projFile, text string, blobSet map[string]bool, addFinding func(file, level, msg string, line int)) {
	if !strings.Contains(text, "/_blob/") {
		return
	}
	reportedOffsets := map[int]bool{}

	for _, loc := range reBlobHex32.FindAllStringSubmatchIndex(text, -1) {
		fullStart, fullEnd := loc[0], loc[1]
		// Skip if immediately followed by another hex digit (longer hex token).
		if fullEnd < len(text) && isHexByte(text[fullEnd]) {
			continue
		}
		id := strings.ToLower(text[loc[2]:loc[3]])
		reportedOffsets[fullStart] = true
		if !blobSet[id] {
			addFinding(projFile, "error", fmt.Sprintf("引用的素材 /_blob/%s 不存在。", id), lineNumberAt(text, fullStart))
		}
	}

	for _, rx := range []*regexp.Regexp{reBlobAttrRef, reBlobCSSRef} {
		for _, loc := range rx.FindAllStringSubmatchIndex(text, -1) {
			idRaw := strings.TrimSpace(text[loc[2]:loc[3]])
			if idRaw == "" || strings.ContainsAny(idRaw, "{}$") {
				continue
			}
			// Find `/_blob/` start offset inside match to deduplicate with hex32 check.
			subIdx := strings.Index(text[loc[0]:loc[1]], "/_blob/")
			blobStart := loc[0]
			if subIdx >= 0 {
				blobStart += subIdx
			}
			if reportedOffsets[blobStart] {
				continue
			}
			idNorm := strings.ToLower(idRaw)
			if dot := strings.IndexByte(idNorm, '.'); dot > 0 {
				idNorm = idNorm[:dot]
			}
			if !isHex32(idNorm) || !blobSet[idNorm] {
				addFinding(projFile, "error", fmt.Sprintf("引用的素材 /_blob/%s 不存在。", idRaw), lineNumberAt(text, blobStart))
			}
		}
	}
}

func normalizeProjectInnerPath(p string) string {
	clean := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	for strings.HasPrefix(clean, "./") {
		clean = strings.TrimPrefix(clean, "./")
	}
	clean = strings.TrimPrefix(clean, "/")
	clean = strings.TrimPrefix(clean, "project/")
	if clean == "" || clean == "." {
		return ""
	}
	cleaned := path.Clean(clean)
	if cleaned == "." || cleaned == "/" || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return ""
	}
	return cleaned
}

func hasDotDotSegment(p string) bool {
	for _, seg := range strings.Split(strings.ReplaceAll(p, "\\", "/"), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func firstNonEmptyString(vals ...any) string {
	for _, v := range vals {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isHex32(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < 32; i++ {
		if !isHexByte(s[i]) {
			return false
		}
	}
	return true
}

func lineNumberAt(s string, offset int) int {
	if offset <= 0 {
		return 1
	}
	if offset > len(s) {
		offset = len(s)
	}
	return 1 + strings.Count(s[:offset], "\n")
}

func indexCaseInsensitive(s, needleLower string) int {
	return strings.Index(strings.ToLower(s), needleLower)
}

func stripHTMLCommentsPreserveLines(s string) string {
	if !strings.Contains(s, "<!--") {
		return s
	}
	var buf bytes.Buffer
	buf.Grow(len(s))
	i := 0
	for i < len(s) {
		if strings.HasPrefix(s[i:], "<!--") {
			end := strings.Index(s[i+4:], "-->")
			if end < 0 {
				end = len(s) - (i + 4)
			}
			chunk := s[i : i+4+end]
			for j := 0; j < len(chunk); j++ {
				if chunk[j] == '\n' {
					buf.WriteByte('\n')
				} else {
					buf.WriteByte(' ')
				}
			}
			if i+4+end+3 <= len(s) {
				buf.WriteString("   ")
				i += 4 + end + 3
			} else {
				i = len(s)
			}
			continue
		}
		buf.WriteByte(s[i])
		i++
	}
	return buf.String()
}

func buildStarterDesktopHTML(title string) string {
	escTitle := html.EscapeString(title)
	return `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>` + escTitle + ` · 桌面端工作台</title>
  <style>
    :root {
      --bg: #F4F5F9;
      --card: #FFFFFF;
      --subtle: #ECEEF4;
      --ink: #181A20;
      --muted: #555966;
      --line: #E0E3EC;
      --accent: #2F5AC7;
      --accent-soft: #EBF0FC;
      --ok: #13733E;
      --ok-bg: #E1F5EA;
    }
    * { box-sizing: border-box; }
    body {
      margin: 0;
      font: 14px/1.55 "Inter", -apple-system, BlinkMacSystemFont, "PingFang SC", "Microsoft YaHei", sans-serif;
      background: var(--bg);
      color: var(--ink);
      -webkit-font-smoothing: antialiased;
    }
    .shell {
      display: grid;
      grid-template-columns: 228px 1fr;
      min-height: 800px;
    }
    .sidebar {
      background: var(--card);
      border-right: 1px solid var(--line);
      padding: 22px 16px;
      display: flex;
      flex-direction: column;
      gap: 18px;
    }
    .brand {
      display: flex;
      align-items: center;
      gap: 10px;
      font-weight: 700;
      font-size: 15px;
      padding: 0 8px;
    }
    .brand-dot {
      width: 26px;
      height: 26px;
      border-radius: 8px;
      background: var(--accent);
      color: #fff;
      display: grid;
      place-items: center;
      font-size: 13px;
    }
    .nav-list {
      display: flex;
      flex-direction: column;
      gap: 4px;
    }
    .nav-btn {
      border: 0;
      background: transparent;
      color: var(--muted);
      text-align: left;
      padding: 9px 12px;
      border-radius: 8px;
      font: inherit;
      font-weight: 550;
      cursor: pointer;
    }
    .nav-btn.active {
      background: var(--accent-soft);
      color: var(--accent);
      font-weight: 650;
    }
    .main {
      padding: 28px 34px;
      display: flex;
      flex-direction: column;
      gap: 22px;
    }
    .top-header {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 16px;
    }
    .headline {
      margin: 0;
      font-size: 22px;
      font-weight: 700;
      letter-spacing: -0.01em;
    }
    .subline {
      margin: 4px 0 0;
      color: var(--muted);
      font-size: 13px;
    }
    .actions {
      display: flex;
      align-items: center;
      gap: 10px;
    }
    .ghost-btn, .primary-btn {
      border-radius: 9px;
      padding: 9px 16px;
      font: inherit;
      font-size: 13px;
      font-weight: 600;
      cursor: pointer;
    }
    .ghost-btn {
      border: 1px solid var(--line);
      background: var(--card);
      color: var(--ink);
    }
    .primary-btn {
      border: 1px solid var(--accent);
      background: var(--accent);
      color: #fff;
    }
    .kpi-grid {
      display: grid;
      grid-template-columns: repeat(3, 1fr);
      gap: 16px;
    }
    .metric-card {
      background: var(--card);
      border: 1px solid var(--line);
      border-radius: 12px;
      padding: 18px 20px;
    }
    .metric-label {
      font-size: 12.5px;
      color: var(--muted);
    }
    .metric-value {
      margin-top: 8px;
      font-size: 28px;
      font-weight: 700;
      font-variant-numeric: tabular-nums;
    }
    .metric-delta {
      display: inline-block;
      margin-top: 8px;
      padding: 2px 8px;
      border-radius: 999px;
      font-size: 11.5px;
      font-weight: 600;
      background: var(--ok-bg);
      color: var(--ok);
      font-variant-numeric: tabular-nums;
    }
    .panel {
      background: var(--card);
      border: 1px solid var(--line);
      border-radius: 12px;
      padding: 20px 22px;
    }
    .panel-head {
      display: flex;
      align-items: center;
      justify-content: space-between;
      margin-bottom: 14px;
    }
    .filter-pills {
      display: inline-flex;
      background: var(--subtle);
      padding: 3px;
      border-radius: 8px;
      gap: 2px;
    }
    .pill-btn {
      border: 0;
      background: transparent;
      color: var(--muted);
      padding: 5px 12px;
      border-radius: 6px;
      font: inherit;
      font-size: 12px;
      font-weight: 600;
      cursor: pointer;
    }
    .pill-btn.active {
      background: var(--card);
      color: var(--ink);
    }
    table {
      width: 100%;
      border-collapse: collapse;
      font-size: 13px;
      font-variant-numeric: tabular-nums;
    }
    th, td {
      text-align: left;
      padding: 11px 10px;
      border-bottom: 1px solid var(--line);
    }
    th {
      color: var(--muted);
      font-weight: 600;
      font-size: 12px;
    }
    tr:last-child td { border-bottom: 0; }
  </style>
</head>
<body>
  <div class="shell">
    <aside class="sidebar">
      <div class="brand">
        <span class="brand-dot">A</span>
        <span>` + escTitle + `</span>
      </div>
      <nav class="nav-list" id="side-nav">
        <button type="button" class="nav-btn active" data-section="overview">全局运营总览</button>
        <button type="button" class="nav-btn" data-section="pipeline">自动化流水线</button>
        <button type="button" class="nav-btn" data-section="audit">合规与质量审计</button>
        <button type="button" class="nav-btn" data-section="settings">团队与权限配置</button>
      </nav>
    </aside>
    <main class="main">
      <header class="top-header">
        <div>
          <h1 class="headline" id="page-heading">` + escTitle + `</h1>
          <p class="subline">实时追踪核心交付指标、响应延迟与关键业务转化漏斗</p>
        </div>
        <div class="actions">
          <button type="button" class="ghost-btn" id="sync-btn">同步最新数据</button>
          <button type="button" class="primary-btn" id="publish-cta">发布正式方案</button>
        </div>
      </header>

      <section class="kpi-grid">
        <div class="metric-card">
          <div class="metric-label">本周活跃转化率</div>
          <div class="metric-value" id="kpi-conv">38.4%</div>
          <span class="metric-delta">较上周 +4.2%</span>
        </div>
        <div class="metric-card">
          <div class="metric-label">端到端 P95 响应耗时</div>
          <div class="metric-value" id="kpi-lat">42 ms</div>
          <span class="metric-delta">优于 SLA 36%</span>
        </div>
        <div class="metric-card">
          <div class="metric-label">月度净留存金额 (NDR)</div>
          <div class="metric-value" id="kpi-ndr">118.6%</div>
          <span class="metric-delta">连续 4 季增长</span>
        </div>
      </section>

      <section class="panel">
        <div class="panel-head">
          <strong>重点模块交付进度</strong>
          <div class="filter-pills" id="range-pills">
            <button type="button" class="pill-btn active" data-range="week">近 7 天</button>
            <button type="button" class="pill-btn" data-range="month">近 30 天</button>
            <button type="button" class="pill-btn" data-range="quarter">本季度</button>
          </div>
        </div>
        <table>
          <thead>
            <tr>
              <th>模块名称</th>
              <th>负责人</th>
              <th>服务可用性</th>
              <th>当前状态</th>
            </tr>
          </thead>
          <tbody>
            <tr>
              <td>实时协同消息网关</td>
              <td>陈工 · 架构组</td>
              <td>99.98%</td>
              <td>已全量上线</td>
            </tr>
            <tr>
              <td>多端结账与风控校验台</td>
              <td>林设计师 · 体验组</td>
              <td>99.95%</td>
              <td>灰度放量 60%</td>
            </tr>
            <tr>
              <td>自动化对账报表引擎</td>
              <td>赵工 · 数据组</td>
              <td>99.99%</td>
              <td>验收通过</td>
            </tr>
          </tbody>
        </table>
      </section>
    </main>
  </div>
  <script>
    const presets = {
      week: { conv: '38.4%', lat: '42 ms', ndr: '118.6%' },
      month: { conv: '41.2%', lat: '39 ms', ndr: '121.0%' },
      quarter: { conv: '44.8%', lat: '37 ms', ndr: '124.5%' }
    };
    document.getElementById('range-pills').addEventListener('click', (e) => {
      const btn = e.target.closest('button[data-range]');
      if (!btn) return;
      document.querySelectorAll('#range-pills .pill-btn').forEach((b) => b.classList.toggle('active', b === btn));
      const d = presets[btn.dataset.range];
      if (d) {
        document.getElementById('kpi-conv').textContent = d.conv;
        document.getElementById('kpi-lat').textContent = d.lat;
        document.getElementById('kpi-ndr').textContent = d.ndr;
      }
    });
    document.getElementById('side-nav').addEventListener('click', (e) => {
      const btn = e.target.closest('.nav-btn');
      if (!btn) return;
      document.querySelectorAll('#side-nav .nav-btn').forEach((b) => b.classList.toggle('active', b === btn));
    });
  </script>
</body>
</html>
`
}

func buildStarterMobileHTML(title string) string {
	escTitle := html.EscapeString(title)
	return `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>` + escTitle + ` · 移动端</title>
  <style>
    :root {
      --bg: #F5F6FA;
      --card: #FFFFFF;
      --ink: #181A20;
      --muted: #5C606E;
      --line: #E2E5EE;
      --accent: #2F5AC7;
    }
    * { box-sizing: border-box; }
    body {
      margin: 0;
      font: 14px/1.5 -apple-system, BlinkMacSystemFont, "PingFang SC", sans-serif;
      background: var(--bg);
      color: var(--ink);
      padding: 20px 18px 28px;
      display: flex;
      flex-direction: column;
      gap: 16px;
    }
    .mobile-top {
      display: flex;
      align-items: center;
      justify-content: space-between;
      padding-top: 6px;
    }
    .tag {
      font-size: 11px;
      font-weight: 650;
      color: var(--accent);
      background: #E9EFFD;
      padding: 3px 9px;
      border-radius: 999px;
    }
    .hero-card {
      background: var(--card);
      border: 1px solid var(--line);
      border-radius: 16px;
      padding: 18px;
    }
    .hero-val {
      font-size: 30px;
      font-weight: 700;
      font-variant-numeric: tabular-nums;
      margin: 6px 0 4px;
    }
    .task-list {
      display: flex;
      flex-direction: column;
      gap: 10px;
    }
    .task-row {
      background: var(--card);
      border: 1px solid var(--line);
      border-radius: 12px;
      padding: 13px 14px;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 10px;
    }
    .cta-mobile {
      margin-top: 6px;
      width: 100%;
      border: 0;
      border-radius: 12px;
      background: var(--accent);
      color: #fff;
      padding: 13px;
      font: inherit;
      font-weight: 650;
      cursor: pointer;
    }
  </style>
</head>
<body>
  <div class="mobile-top">
    <strong style="font-size:16px;">` + escTitle + `</strong>
    <span class="tag">移动审批端</span>
  </div>
  <div class="hero-card">
    <div style="font-size:12px;color:var(--muted);">今日待确认上线单</div>
    <div class="hero-val" id="m-count">3 项就绪</div>
    <div style="font-size:12px;color:#13733E;">全部自动化回归检查已通过</div>
  </div>
  <div class="task-list">
    <div class="task-row">
      <div>
        <div style="font-weight:600;font-size:13.5px;">支付网关灰度放量</div>
        <div style="font-size:12px;color:var(--muted);">P95 延迟 42ms · 零异常</div>
      </div>
      <span class="tag">待签批</span>
    </div>
    <div class="task-row">
      <div>
        <div style="font-weight:600;font-size:13.5px;">新版结账页动效上线</div>
        <div style="font-size:12px;color:var(--muted);">移动端转化率 +4.2%</div>
      </div>
      <span class="tag">已就绪</span>
    </div>
  </div>
  <button type="button" class="cta-mobile" id="approve-btn">一键确认并同步团队</button>
  <script>
    document.getElementById('approve-btn').addEventListener('click', function () {
      this.textContent = '已确认发布 · 已通知团队';
      document.getElementById('m-count').textContent = '全部已签批';
    });
  </script>
</body>
</html>
`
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
html.al-compact header.topbar,html.al-compact .left-rail,html.al-compact .canvas-hud,html.al-compact .mode-hint-banner,html.al-compact #code-dock-toggle-btn{display:none!important}
html.al-compact .workspace{display:flex;flex-direction:column;flex:1 1 0;min-height:0}
html.al-compact .center-column{flex:1 1 0;flex-direction:column;margin:0;border-radius:0;border-top:1px solid var(--m3-line)}
html.al-compact .bar2{padding-top:0;min-height:38px}
html.al-compact .bar2 .alc-btn{flex:1 1 auto;padding:0 8px}
.alc-board{flex:1 1 0;min-width:0;justify-content:flex-start}
.alc-board b{font-weight:600;font-variant-numeric:tabular-nums}
html.al-compact .source-drawer.open,html.al-compact .center-column.left-code-split .source-drawer.open{flex:0 0 56%;width:auto;height:auto;order:0;border-right:0;border-top:1px solid var(--m3-line)}
html.al-compact .drawer-bar{flex-wrap:wrap;padding:6px 10px}
html.al-compact .drawer-bar strong,html.al-compact #code-metrics-badge{display:none}
html.al-compact #code-target-select{max-width:180px}
html.al-compact .line-gutter{width:32px}
html.al-compact .code-textarea{font-size:12px}
html.al-compact .pin-popover{left:12px!important;right:12px;top:auto!important;bottom:12px;width:auto;max-height:60vh;overflow-y:auto}
html.al-compact .redpen-subbar{position:fixed;top:94px;left:12px;right:12px;max-width:none;transform:none;z-index:40;overflow-x:auto}
html.al-compact .modal-card,html.al-compact .modal-card.wide{width:100%}
html.al-compact .form-grid,html.al-compact .history-layout{grid-template-columns:1fr}
html.al-compact .history-layout{min-height:0;max-height:none}
html.al-compact .play-top{height:auto;padding:8px 10px;flex-wrap:wrap}
html.al-compact .toast{top:94px;bottom:auto}
.alc-float{position:absolute;left:0;right:0;bottom:calc(12px + env(safe-area-inset-bottom,0px));z-index:40;justify-content:center;gap:8px;pointer-events:none}
.alc-float .alc-btn{pointer-events:auto;height:36px;border-radius:18px;padding:0 16px;box-shadow:var(--m3-elev-2);background:var(--m3-low)}
/* one board on stage */
html.alc-single .canvas-viewport{overflow:auto;scrollbar-width:none;touch-action:pan-x pan-y;overscroll-behavior:contain;background-image:none}
html.alc-single .canvas-viewport::-webkit-scrollbar{display:none}
html.alc-single .canvas-viewport.mode-redpen .board-hit-layer{touch-action:none}
html.alc-single .artboard-header,html.alc-single .device-chrome-bar,html.alc-single .mobile-notch,html.alc-single .resize-handle,html.alc-single .canvas-note{display:none!important}
html.alc-single .artboard-unit .artboard-bezel{padding:0;border:0;outline:0;border-radius:0;background:transparent}
html.alc-single .artboard-unit .board-screen{border-radius:0;box-shadow:0 0 0 calc(1px*var(--alc-k,1)) var(--m3-outline)}
/* Boards off stage keep their real size: their scripts and media queries must not see a zero-width page. */
html.alc-single .artboard-unit:not(.selected),html.alc-missing .artboard-unit{left:var(--alc-x,0)!important;top:var(--alc-y,0)!important;transform:scale(.001);transform-origin:0 0;visibility:hidden;pointer-events:none}
html.alc-single .comment-pin,html.alc-single .comment-pin:hover,html.alc-single .comment-pin.active{transform-origin:50% 100%;transform:translate(-50%,-100%) scale(var(--alc-k,1))}
html.alc-single .inspect-box{border-width:calc(2px*var(--alc-k,1))}
html.alc-single .inspect-tag{display:none}
.alc-end{position:absolute;left:0;width:1px;height:1px;display:none}
html.alc-single .alc-end{display:block}
/* grid overview reuses the live board frames instead of loading them twice */
html.alc-grid .canvas-viewport{overflow-y:auto;overflow-x:hidden;touch-action:pan-y;background-image:none}
html.alc-grid .canvas-world{transform:none!important}
html.alc-grid .canvas-note,html.alc-grid .artboard-header,html.alc-grid .device-chrome-bar,html.alc-grid .mobile-notch,html.alc-grid .resize-handle,html.alc-grid .board-pins-layer{display:none!important}
html.alc-grid .artboard-unit{left:0!important;top:0!important;transform-origin:0 0;transform:translate(var(--gx),var(--gy)) scale(var(--gs))}
html.alc-grid .artboard-unit .artboard-bezel{padding:0;border:0;outline:0;border-radius:0}
.alc-tiles{position:absolute;inset:0 0 auto 0;z-index:30}
html.al-compact .alc-tiles{display:block}
.alc-tile{position:absolute;display:flex;align-items:flex-end;padding:0;border:1px solid var(--m3-outline);border-radius:12px;background:transparent;color:var(--m3-ink);cursor:pointer;font:inherit}
.alc-tile[aria-current="true"]{border:2px solid var(--m3-primary)}
.alc-tile span{width:100%;padding:0 8px;height:28px;line-height:28px;font-size:12px;font-weight:500;text-align:left;background:var(--m3-low);border-radius:0 0 11px 11px}
.alc-tile:focus-visible{outline:2px solid var(--m3-primary);outline-offset:2px}
/* ?al_artboard=<file>: nothing but the board */
html.al-artboard .app>:not(.workspace),html.al-artboard .left-rail,html.al-artboard .right-rail,html.al-artboard .canvas-hud,html.al-artboard .mode-hint-banner,html.al-artboard .redpen-subbar,html.al-artboard .source-drawer,html.al-artboard .pin-popover,html.al-artboard .board-pins-layer,html.al-artboard .alc-ui{display:none!important}
html.al-artboard .app{display:block;height:100vh;height:100dvh}
html.al-artboard .workspace{display:flex;height:100%}
html.al-artboard .center-column{flex:1 1 0;margin:0;border:0;border-radius:0}
html.al-artboard .artboard-unit .board-screen{box-shadow:none}
.alc-none{position:absolute;inset:0;display:none;align-items:center;justify-content:center;padding:24px;text-align:center;font-size:13px;color:var(--m3-ink-2)}
html.alc-missing .alc-none{display:flex}
html.alc-missing .canvas-note{display:none}
.alc-item{display:flex;align-items:center;gap:8px;width:100%;min-height:44px;padding:6px 12px;border:0;border-radius:12px;background:transparent;color:var(--m3-ink);font:inherit;font-size:13.5px;text-align:left;cursor:pointer}
.alc-item[aria-current="true"]{background:var(--m3-sec-container);color:var(--m3-on-sec-container);font-weight:600}
.alc-item small{flex:none;font-size:11.5px;font-variant-numeric:tabular-nums;font-weight:400}
.alc-note{display:flex;flex-direction:column;gap:6px}
.alc-note .alc-row{justify-content:space-between}
.alc-dot{width:24px;height:24px;padding:0;border-radius:50%;border:1px solid rgba(0,0,0,.2);cursor:pointer}
.alc-dot[aria-pressed="true"]{outline:2px solid var(--m3-primary);outline-offset:2px}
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
  const root = document.documentElement;
  const vp = $('canvas-viewport');
  const world = $('canvas-world');
  const wanted = new URLSearchParams(location.search).get('al_artboard');
  const cleanName = (s) => String(s || '').trim().replace(/^\.?\/+/, '').replace(/^project\//, '');
  function lockedBoard() {
    const name = cleanName(wanted);
    const leaf = name.split('/').pop();
    return state.boards.find((b) => [b.file, b.id, b.key].some((v) => cleanName(v) === name)) ||
      state.boards.find((b) => cleanName(b.file) === name + '.html') ||
      state.boards.find((b) => cleanName(b.file).split('/').pop() === leaf) || null;
  }
  let grid = false;
  let zoomBy = 1;
  let placed = '';
  let desktopCamera = null;
  const single = () => !!wanted || (alc.on && !grid);
  const end = h('div', { class: 'alc-end' });
  const tiles = h('div', { class: 'alc-ui alc-tiles', hidden: true });
  vp.append(end, tiles, h('div', { class: 'alc-none', role: 'status' }, '没有找到画板 ' + cleanName(wanted)));
  /* ---- stage: true board size, scaled by the editor's own camera, so hit tests and pins stay exact ---- */
  function stageBoard() {
    const b = getSelectedBoard();
    if (!b) return;
    const vw = vp.clientWidth;
    const vh = vp.clientHeight;
    if (!vw || !vh) return;
    const key = [b.id, b.x, b.y, b.w, b.h, vw, vh, zoomBy].join('|');
    if (key === placed) return;
    const moved = placed.split('|')[0] !== b.id;
    placed = key;
    const edge = wanted ? 0 : 14;
    const z = Math.min(1, (vw - edge * 2) / b.w) * zoomBy;
    const foot = wanted ? 0 : 64;
    const left = Math.max(edge, (vw - b.w * z) / 2);
    const top = Math.max(wanted ? 0 : 10, (vh - foot - b.h * z) / 2);
    state.zoom = z;
    state.panX = left - b.x * z;
    state.panY = top - b.y * z;
    baseCamera();
    if (state.zoom !== z) {
      /* The desktop camera stops at 15%; very wide boards need less to fit a phone. */
      state.zoom = z;
      world.style.transform = 'translate3d(' + state.panX + 'px, ' + state.panY + 'px, 0) scale(' + z + ')';
    }
    world.style.setProperty('--alc-x', Math.round(b.x) + 'px');
    world.style.setProperty('--alc-y', Math.round(b.y) + 'px');
    world.style.setProperty('--alc-k', String(Math.max(1, 0.9 / z)));
    end.style.top = Math.round(top + b.h * z + foot) + 'px';
    if (moved) { vp.scrollTop = 0; vp.scrollLeft = 0; }
  }
  function layGrid() {
    const gap = 12;
    const cols = Math.max(2, Math.floor(vp.clientWidth / 220));
    const cw = (vp.clientWidth - gap * (cols + 1)) / cols;
    const ch = Math.round(cw * 0.68);
    const nodes = state.boards.map((b, i) => {
      const x = gap + (i % cols) * (cw + gap);
      const y = gap + Math.floor(i / cols) * (ch + 28 + gap);
      const s = Math.min(cw / b.w, ch / b.h);
      const unit = world.querySelector('.artboard-unit[data-board-id="' + CSS.escape(b.id) + '"]');
      if (unit) {
        unit.style.setProperty('--gx', x + (cw - b.w * s) / 2 + 'px');
        unit.style.setProperty('--gy', y + (ch - b.h * s) / 2 + 'px');
        unit.style.setProperty('--gs', String(s));
      }
      return h('button', { class: 'alc-tile', 'aria-current': String(b.id === state.selectedBoardId), 'aria-label': '打开画板 ' + b.title,
        style: 'left:' + x + 'px;top:' + y + 'px;width:' + cw + 'px;height:' + (ch + 28) + 'px', onclick: () => openBoard(b.id) },
        h('span', { class: 'alc-trunc' }, b.title));
    });
    tiles.replaceChildren(...nodes);
  }
  function refresh() {
    const missing = !!wanted && !!state.canvasDoc && !lockedBoard();
    const over = alc.on && grid && !wanted;
    root.classList.toggle('alc-single', single() && !missing);
    root.classList.toggle('alc-missing', missing);
    root.classList.toggle('alc-grid', over);
    tiles.hidden = !over;
    if (over) layGrid();
    else if (single()) stageBoard();
    if (alc.on) syncBars();
  }
  function setGrid(next) {
    grid = next;
    placed = '';
    vp.scrollTop = 0;
    if (grid && $('pin-popover').classList.contains('open')) closePinPopover();
    refresh();
  }
  function openBoard(id) {
    if (state.codeOpen && state.codeDirty && id !== state.selectedBoardId) {
      showToast('源码还没保存，先保存或收起再切换画板');
      return;
    }
    if ($('pin-popover').classList.contains('open')) closePinPopover();
    grid = false;
    zoomBy = 1;
    placed = '';
    focusArtboard(id, false);
    const b = getSelectedBoard();
    if (state.codeOpen && b && state.codeTargetFile !== b.file) openSourceDrawerFor(b.file);
  }
  function step(delta) {
    const n = state.boards.length;
    const at = state.boards.findIndex((b) => b.id === state.selectedBoardId);
    if (n) openBoard(state.boards[(at + delta + n) % n].id);
  }
  /* ---- bars ---- */
  const nameBtn = btn('', () => openBoards(), 'alc-board');
  const prevBtn = btn('‹', () => step(-1), 'ico', { 'aria-label': '上一个画板' });
  const nextBtn = btn('›', () => step(1), 'ico', { 'aria-label': '下一个画板' });
  const gridBtn = btn('宫格总览', () => setGrid(!grid));
  const playBtn = btn('交互试玩', () => pick('play'));
  const markBtn = btn('点选批注', () => pick('inspect'));
  const codeBtn = btn('源码速改', () => {
    if (state.codeOpen) { closeCode(); return; }
    if (grid) setGrid(false);
    openSourceDrawerFor(getSelectedBoard()?.file);
  });
  document.querySelector('.app').prepend(
    h('div', { class: 'alc-ui alc-bar' }, prevBtn, nameBtn, nextBtn, gridBtn),
    h('div', { class: 'alc-ui alc-bar bar2' }, playBtn, markBtn, codeBtn, btn('更多', () => openMore())));
  const railBtn = btn('批注抽屉', () => setRailOpen(true));
  const notesBtn = btn('画布便签', () => openNotes());
  $('center-column').append(h('div', { class: 'alc-ui alc-float' }, railBtn, notesBtn));
  const closeCode = () => alc.tap('code-close-btn');
  function pick(mode) {
    if (state.codeOpen && !state.codeDirty) closeCode();
    if (grid) setGrid(false);
    setInteractionMode(mode);
  }
  function syncBars() {
    const n = state.boards.length;
    const at = state.boards.findIndex((b) => b.id === state.selectedBoardId);
    const b = state.boards[at];
    nameBtn.replaceChildren(h('b', {}, n ? (at + 1) + '/' + n : '0/0'), h('span', { class: 'alc-trunc' }, b ? '· ' + b.title : '· 暂无画板'));
    nameBtn.setAttribute('aria-label', '切换画板，当前 ' + (b ? b.title : '无'));
    prevBtn.disabled = nextBtn.disabled = n < 2;
    gridBtn.setAttribute('aria-pressed', String(grid));
    playBtn.setAttribute('aria-pressed', String(!state.codeOpen && state.mode === 'play'));
    markBtn.setAttribute('aria-pressed', String(!state.codeOpen && state.mode === 'inspect'));
    codeBtn.setAttribute('aria-pressed', String(!!state.codeOpen));
    railBtn.textContent = '批注抽屉 (' + state.comments.filter((t) => t.status !== 'resolved').length + ')';
    notesBtn.textContent = '画布便签 (' + state.notes.length + ')';
    railBtn.parentNode.hidden = !!state.codeOpen;
  }
  /* ---- sheets ---- */
  const boardsSheet = alc.sheet('切换画板');
  function openBoards() {
    const rows = state.boards.map((b) => h('button', { class: 'alc-item', 'aria-current': String(b.id === state.selectedBoardId), onclick: () => { boardsSheet.close(); openBoard(b.id); } },
      h('span', { class: 'alc-grow alc-trunc' }, b.title), h('small', {}, Math.round(b.w) + '×' + Math.round(b.h))));
    boardsSheet.body.replaceChildren(h('div', {}, ...(rows.length ? rows : [h('div', { class: 'alc-hint' }, '还没有画板。')])),
      ...(canEdit() ? [section('新建画板', h('div', { class: 'alc-row' }, ...[['desktop-1440', '桌面 1440'], ['desktop-1280', '桌面 1280'], ['tablet-768', '平板 768'], ['mobile-390', '手机 390'], ['card-640', '卡片 640']].map(([id, label]) =>
        btn(label, () => { boardsSheet.close(); grid = false; placed = ''; void quickCreatePresetBoard(id); })),
        btn('自定义', () => { boardsSheet.close(); openBoardModalForCreate(); })))] : []));
    boardsSheet.open();
  }
  const notesSheet = alc.sheet('画布便签');
  const NOTE_COLORS = { yellow: ['柠檬黄', '#FFE675'], peach: ['珊瑚橙', '#FFC49B'], green: ['薄荷绿', '#AEEBBF'], blue: ['晴空蓝', '#B5D8FF'], pink: ['樱花粉', '#F7B7D3'] };
  let noteKey = '';
  const noteNode = (id) => world.querySelector('.canvas-note[data-note-id="' + CSS.escape(id) + '"]');
  function drawNotes() {
    if (!notesSheet.isOpen) return;
    const key = canEdit() + '|' + state.notes.map((n) => n.id + n.color).join('|');
    if (key !== noteKey) {
      noteKey = key;
      const active = document.activeElement && document.activeElement.dataset ? document.activeElement.dataset.alcNote : '';
      notesSheet.body.replaceChildren(...(state.notes.length ? state.notes.map((n) => {
        const area = h('textarea', { class: 'alc-in', rows: 2, readOnly: !canEdit(), placeholder: '记录评审结论或待办要点', 'aria-label': '便签内容' });
        area.dataset.alcNote = n.id;
        area.value = n.text || '';
        area.addEventListener('input', () => alc.grow(area));
        /* Same path as typing in the note on the canvas: its change handler updates the model and saves. */
        area.addEventListener('change', () => { const ta = noteNode(n.id)?.querySelector('textarea'); if (ta) { ta.value = area.value; ta.dispatchEvent(new Event('change')); } });
        return h('div', { class: 'alc-note' }, area, canEdit() ? h('div', { class: 'alc-row' },
          h('div', { class: 'alc-row' }, ...Object.entries(NOTE_COLORS).map(([c, [label, hex]]) => h('button', { class: 'alc-dot', style: 'background:' + hex, 'aria-label': label, 'aria-pressed': String((n.color || 'yellow') === c),
            onclick: () => noteNode(n.id)?.querySelector('[data-nc="' + c + '"]').click() }))),
          alc.confirmBtn('删除', '确认删除', () => noteNode(n.id)?.querySelector('[data-del-note]').click())) : null);
      }) : [h('div', { class: 'alc-hint' }, '还没有便签，记下的内容也会出现在桌面画布上。')]));
      const again = active && notesSheet.body.querySelector('[data-alc-note="' + CSS.escape(active) + '"]');
      if (again) again.focus();
    }
    state.notes.forEach((n) => {
      const area = notesSheet.body.querySelector('[data-alc-note="' + CSS.escape(n.id) + '"]');
      if (!area || area === document.activeElement) return;
      if (area.value !== (n.text || '') || !area.style.height) { area.value = n.text || ''; alc.grow(area); }
    });
  }
  function openNotes() {
    noteKey = '';
    notesSheet.actions.replaceChildren(...(canEdit() ? [btn('+ 便签', () => void addStickyNoteOnCanvas(), 'ton')] : []));
    notesSheet.open();
    drawNotes();
  }
  const more = alc.sheet('画布与更多');
  function openMore() {
    const edit = canEdit();
    const b = getSelectedBoard();
    const go = (fn) => () => { more.close(); fn(); };
    const nav = (act) => () => document.querySelector('#board-nav-list [data-nav-act="' + act + '"][data-bid="' + CSS.escape(b.id) + '"]')?.click();
    const title = h('input', { class: 'alc-in', value: $('canvas-title-input').value, readOnly: !edit, 'aria-label': '画布标题' });
    title.addEventListener('change', () => { $('canvas-title-input').value = title.value; $('canvas-title-input').dispatchEvent(new Event('change')); });
    more.body.replaceChildren(
      ...(b ? [section('当前画板 ' + b.title, h('div', { class: 'alc-row' },
        btn('全屏试玩', go(() => openFullscreenPlay(b.id))), btn('红笔圈画', go(() => pick('redpen')), '', { 'aria-pressed': String(state.mode === 'redpen') }),
        edit ? btn('标题与尺寸', go(() => openBoardModalForEdit(b.id))) : null, edit ? btn('复制画板', go(nav('dup'))) : null,
        edit && state.boards.length > 1 ? alc.confirmBtn('删除画板', '确认删除', go(nav('del'))) : null))] : []),
      section('画布', title, h('div', { class: 'alc-row' }, btn('共享', go(() => alc.tap('share-btn'))), btn('历史版本', go(() => alc.tap('history-btn'))),
        edit ? btn('上传素材', go(() => alc.tap('upload-asset-btn'))) : null,
        btn('导出当前画板', go(() => document.querySelector('#export-menu [data-export="current"]').click())), btn('导出离线合集', go(() => document.querySelector('#export-menu [data-export="bundle"]').click())), alc.hubBack())));
    more.open();
  }
  /* ---- hooks ---- */
  const baseCamera = applyCameraTransform;
  const baseFit = fitAllArtboards;
  fitAllArtboards = function (animate) {
    if (!alc.on && !wanted) { baseFit(animate); return; }
    zoomBy = 1; placed = ''; refresh();
  };
  const baseFocus = focusArtboard;
  focusArtboard = function (id, animate) {
    if (!alc.on && !wanted) { baseFocus(id, animate); return; }
    const b = state.boards.find((x) => x.id === id || x.file === id);
    if (!b) return;
    if (!wanted) { state.selectedBoardId = b.id; grid = false; }
    syncSelectedBoardClasses();
    renderLeftNavigator();
  };
  const baseSelected = syncSelectedBoardClasses;
  syncSelectedBoardClasses = function () {
    if (wanted) { const b = lockedBoard(); if (b) state.selectedBoardId = b.id; }
    baseSelected();
    if (alc.on || wanted) refresh();
  };
  const baseNav = renderLeftNavigator;
  renderLeftNavigator = function () { baseNav(); if (alc.on) { refresh(); drawNotes(); } };
  const baseMode = setInteractionMode;
  setInteractionMode = function (mode) { baseMode(wanted ? 'play' : mode); if (alc.on) syncBars(); };
  const baseCode = openSourceDrawerFor;
  openSourceDrawerFor = function (file) { baseCode(file); if (alc.on) syncBars(); };
  $('code-close-btn').addEventListener('click', () => { if (alc.on) syncBars(); });
  const baseComments = syncComments;
  syncComments = function () { baseComments(); if (alc.on) syncBars(); };
  /* The desktop surface pans by hand; one fitted board scrolls natively, which also works from inside its frame. */
  const stop = (e) => { if (alc.on || wanted) e.stopPropagation(); };
  vp.addEventListener('wheel', (e) => {
    if (!alc.on && !wanted) return;
    e.stopImmediatePropagation();
    if (!e.ctrlKey && !e.metaKey) return;
    e.preventDefault();
    if (!single()) return;
    const box = vp.getBoundingClientRect();
    const px = e.clientX - box.left;
    const py = e.clientY - box.top;
    const wx = (px + vp.scrollLeft - state.panX) / state.zoom;
    const wy = (py + vp.scrollTop - state.panY) / state.zoom;
    zoomBy = Math.max(1, Math.min(6, zoomBy * Math.exp(-e.deltaY * 0.0045)));
    stageBoard();
    vp.scrollLeft = wx * state.zoom + state.panX - px;
    vp.scrollTop = wy * state.zoom + state.panY - py;
  }, { capture: true, passive: false });
  vp.addEventListener('pointerdown', (e) => {
    if (!(e.button === 1 || state.spacePressed || e.target === vp || e.target === world || e.target === end)) return;
    if ((alc.on || wanted) && $('pin-popover').classList.contains('open')) closePinPopover();
    stop(e);
  }, true);
  /* Inspect opens its comment box on pointerdown. For a finger that would fire on every scroll,
     so hold the press and replay it only when it turns out to be a tap. */
  let press = null;
  vp.addEventListener('pointerdown', (e) => {
    press = null;
    if (!alc.on || wanted || e.pointerType !== 'touch' || state.mode !== 'inspect' || !e.target.closest('.board-hit-layer')) return;
    e.stopImmediatePropagation();
    press = { id: e.pointerId, x: e.clientX, y: e.clientY, target: e.target };
  }, true);
  vp.addEventListener('pointerup', (e) => {
    const held = press;
    press = null;
    if (!held || held.id !== e.pointerId || Math.hypot(e.clientX - held.x, e.clientY - held.y) > 8) return;
    held.target.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, cancelable: true, button: 0, pointerType: 'mouse', clientX: e.clientX, clientY: e.clientY }));
  }, true);
  vp.addEventListener('pointercancel', () => { press = null; }, true);
  const baseLocate = locateAndHighlightThread;
  locateAndHighlightThread = function (id) {
    baseLocate(id);
    const t = state.comments.find((x) => x.id === id);
    const rect = alc.on && t && parseThreadBoardAndSelector(t).rect;
    if (rect && Number.isFinite(Number(rect.y))) vp.scrollTop = Number(rect.y) * state.zoom + state.panY - 90;
  };
  new ResizeObserver(() => { if (alc.on || wanted) refresh(); }).observe(vp);
  alc.parkRail($('right-rail'), setRailOpen, () => !$('workspace').classList.contains('hide-right'), () => $('workspace').classList.add('hide-right'));
  alc.onChange((compact) => {
    const el = document.activeElement;
    if (el && world.contains(el)) el.blur();
    placed = '';
    zoomBy = 1;
    if (compact) {
      if (state.initialFitted && !wanted) desktopCamera = { panX: state.panX, panY: state.panY, zoom: state.zoom };
      refresh();
      return;
    }
    grid = false;
    refresh();
    if (wanted) return;
    vp.scrollTop = 0;
    vp.scrollLeft = 0;
    if (desktopCamera) { Object.assign(state, desktopCamera); baseCamera(); }
    else baseFit(false);
  });
  if (wanted) { root.classList.add('al-artboard'); setInteractionMode('play'); }
  alc.apply();
})();
`
