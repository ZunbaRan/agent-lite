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
	return embeddedEditorHTML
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
