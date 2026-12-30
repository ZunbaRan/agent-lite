package wbcore

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// MarkerRelPath is the canonical manifest file identifying a Whiteboard Studio folder.
const MarkerRelPath = "db/board/meta.json"

//go:embed wb_ui/index.html
var embeddedEditorHTML string

// EditorHTML returns the self-contained Chinese 4-skin infinite whiteboard web editor HTML.
func EditorHTML() string {
	return composedEditorHTML
}

// Finding represents a validation diagnostic produced by Check.
type Finding struct {
	File    string `json:"file"`
	Level   string `json:"level"` // "error" | "warning" | "info"
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

// IsWhiteboardFolder reports whether absRoot contains db/board/meta.json.
func IsWhiteboardFolder(absRoot string) bool {
	if strings.TrimSpace(absRoot) == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(absRoot, filepath.FromSlash(MarkerRelPath)))
	return err == nil && !st.IsDir()
}

// ReadTitle reads the human-readable title from <absRoot>/db/board/meta.json.
func ReadTitle(absRoot string) string {
	raw, err := os.ReadFile(filepath.Join(absRoot, filepath.FromSlash(MarkerRelPath)))
	if err == nil {
		var m struct {
			Title string `json:"title"`
		}
		if json.Unmarshal(raw, &m) == nil && strings.TrimSpace(m.Title) != "" {
			return strings.TrimSpace(m.Title)
		}
	}
	base := filepath.Base(filepath.Clean(absRoot))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "Whiteboard 无限白板"
	}
	return base
}

func writeAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".wb-tmp-*")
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

func writeJSONDoc(dst string, val any) error {
	raw, err := json.MarshalIndent(val, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(dst, append(raw, '\n'), 0o644)
}

// Scaffold initializes a new Whiteboard Studio folder at absRoot with db/board/meta.json,
// 3 clean Chinese starter nodes, and 2 connected arrows.
func Scaffold(absRoot, title string) error {
	absRoot = strings.TrimSpace(absRoot)
	if absRoot == "" {
		return errors.New("wbcore: absRoot is empty")
	}
	cleanRoot, err := filepath.Abs(absRoot)
	if err != nil {
		return err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "系统架构与流程白板"
	}

	meta := map[string]any{
		"v":     1,
		"title": title,
		"order": []string{"n1", "n2", "n3", "a1", "a2"},
	}
	inks := map[string]any{
		"colors": map[string]any{},
	}
	starterElements := map[string]map[string]any{
		"n1": {
			"type":  "shape",
			"kind":  "rounded",
			"x":     120,
			"y":     200,
			"w":     220,
			"h":     92,
			"text":  "需求输入与上下文\n用户目标 · 约束边界",
			"color": "blue",
		},
		"n2": {
			"type":  "shape",
			"kind":  "rect",
			"x":     450,
			"y":     200,
			"w":     240,
			"h":     92,
			"text":  "Agent 协同编排引擎\n任务拆解 · 状态实时同步",
			"color": "purple",
		},
		"n3": {
			"type":  "note",
			"x":     800,
			"y":     176,
			"w":     220,
			"h":     140,
			"text":  "交付与评审清单\n• 架构流图推演\n• 局域网打点批注\n• 导出矢量 SVG / PNG",
			"color": "yellow",
			"tilt":  0,
		},
		"a1": {
			"type":     "arrow",
			"from":     "n1",
			"to":       "n2",
			"fromSide": "E",
			"toSide":   "W",
			"route":    "curved",
			"head":     "end",
			"dash":     false,
			"color":    "ink",
			"label":    "解析意图",
		},
		"a2": {
			"type":     "arrow",
			"from":     "n2",
			"to":       "n3",
			"fromSide": "E",
			"toSide":   "W",
			"route":    "orthogonal",
			"head":     "end",
			"dash":     false,
			"color":    "terracotta",
			"label":    "实时产出",
		},
	}

	if err := writeJSONDoc(filepath.Join(cleanRoot, "db", "board", "meta.json"), meta); err != nil {
		return err
	}
	if err := writeJSONDoc(filepath.Join(cleanRoot, "db", "board", "inks.json"), inks); err != nil {
		return err
	}
	ids := make([]string, 0, len(starterElements))
	for id := range starterElements {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p := filepath.Join(cleanRoot, "db", "elements", id+".json")
		if err := writeJSONDoc(p, starterElements[id]); err != nil {
			return err
		}
	}
	return nil
}

// ---------- Canonical Type & Element Recognition ----------

var shapeVariantMap = map[string]string{
	"shape":         "rect",
	"rect":          "rect",
	"rectangle":     "rect",
	"box":           "rect",
	"card":          "rounded",
	"rounded":       "rounded",
	"roundrect":     "rounded",
	"rounded-rect":  "rounded",
	"pill":          "pill",
	"capsule":       "pill",
	"stadium":       "pill",
	"ellipse":       "ellipse",
	"circle":        "ellipse",
	"oval":          "ellipse",
	"diamond":       "diamond",
	"rhombus":       "diamond",
	"decision":      "diamond",
	"hexagon":       "hexagon",
	"parallelogram": "parallelogram",
	"cylinder":      "cylinder",
	"database":      "cylinder",
	"db":            "cylinder",
	"triangle":      "triangle",
}

func classifyElementCategory(obj map[string]any) (category string, shapeKind string, ok bool) {
	rawType := strings.ToLower(strings.TrimSpace(asString(obj["type"])))
	rawKind := strings.ToLower(strings.TrimSpace(asString(obj["kind"])))
	rawShape := strings.ToLower(strings.TrimSpace(asString(obj["shape"])))

	for _, tok := range []string{rawType, rawKind, rawShape} {
		if tok == "" {
			continue
		}
		switch tok {
		case "note", "sticky", "sticky-note", "postit", "memo":
			return "note", "note", true
		case "container", "frame", "group", "section", "zone", "swimlane", "cluster":
			return "container", "container", true
		case "text", "label", "heading", "title":
			return "text", "text", true
		case "arrow", "line", "edge", "connector", "link", "relation", "connection":
			return "arrow", tok, true
		case "image", "img", "picture", "photo":
			return "image", "image", true
		case "stroke", "freedraw", "freehand", "path", "draw", "ink", "pen", "scribble", "polyline":
			return "stroke", "stroke", true
		}
		if sk, isShape := shapeVariantMap[tok]; isShape {
			// Check if a more specific shape kind is provided in kind or shape.
			if rawKind != "" {
				if k2, ok2 := shapeVariantMap[rawKind]; ok2 && rawKind != "shape" {
					sk = k2
				}
			}
			if rawShape != "" {
				if s2, ok2 := shapeVariantMap[rawShape]; ok2 && rawShape != "shape" {
					sk = s2
				}
			}
			return "shape", sk, true
		}
	}
	return "", "", false
}

func normalizeDocKey(rawKey string) (docKey string, fileLabel string) {
	k := strings.TrimSpace(filepath.ToSlash(rawKey))
	k = strings.TrimPrefix(k, "./")
	k = strings.TrimPrefix(k, "/")
	k = strings.TrimPrefix(k, "db/")
	k = strings.TrimSuffix(k, ".json")
	if k == "" {
		return "", "db/"
	}
	if strings.HasSuffix(k, "/") {
		return k, "db/" + k
	}
	return k, "db/" + k + ".json"
}

// Check validates a whiteboard document map (as returned by DbStore.ReadAllText,
// keyed by paths such as "board/meta" and "elements/<id>").
// It reports Level="error" only on missing/invalid board/meta, malformed JSON,
// or broken/empty/unrecognized element objects.
func Check(docs map[string]string) []Finding {
	findings := []Finding{}
	normDocs := make(map[string]struct {
		file string
		raw  string
	}, len(docs))

	keys := make([]string, 0, len(docs))
	for k := range docs {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, origKey := range keys {
		dk, fl := normalizeDocKey(origKey)
		if dk == "" {
			findings = append(findings, Finding{
				File:    fl,
				Level:   "error",
				Message: "无效的白板文档路径。",
			})
			continue
		}
		normDocs[dk] = struct {
			file string
			raw  string
		}{file: fl, raw: docs[origKey]}
	}

	metaEntry, hasMeta := normDocs["board/meta"]
	if !hasMeta {
		findings = append(findings, Finding{
			File:    "db/board/meta.json",
			Level:   "error",
			Message: "缺少白板元数据文件 db/board/meta.json。",
		})
	} else {
		metaObj, err := parseJSONObject(metaEntry.raw)
		if err != nil {
			findings = append(findings, Finding{
				File:    metaEntry.file,
				Level:   "error",
				Message: fmt.Sprintf("board/meta 不是合法的 JSON 对象: %v", err),
			})
		} else {
			if ord, exists := metaObj["order"]; exists && ord != nil {
				if _, ok := ord.([]any); !ok {
					findings = append(findings, Finding{
						File:    metaEntry.file,
						Level:   "error",
						Message: "board/meta 中的 order 字段必须是字符串数组。",
					})
				}
			}
		}
	}

	normKeys := make([]string, 0, len(normDocs))
	for k := range normDocs {
		if k == "board/meta" {
			continue
		}
		normKeys = append(normKeys, k)
	}
	sort.Strings(normKeys)

	for _, dk := range normKeys {
		entry := normDocs[dk]
		obj, err := parseJSONObject(entry.raw)
		if err != nil {
			findings = append(findings, Finding{
				File:    entry.file,
				Level:   "error",
				Message: fmt.Sprintf("JSON 解析失败或不是对象: %v", err),
			})
			continue
		}
		if !strings.HasPrefix(dk, "elements/") {
			continue
		}
		elID := strings.TrimPrefix(dk, "elements/")
		if strings.TrimSpace(elID) == "" || strings.Contains(elID, "/") {
			findings = append(findings, Finding{
				File:    entry.file,
				Level:   "error",
				Message: fmt.Sprintf("无效的图元路径 %q（应为 elements/<id>）。", dk),
			})
			continue
		}
		if len(obj) == 0 {
			findings = append(findings, Finding{
				File:    entry.file,
				Level:   "error",
				Message: "图元文档不能为空对象 {}。",
			})
			continue
		}

		cat, _, ok := classifyElementCategory(obj)
		if !ok {
			findings = append(findings, Finding{
				File:    entry.file,
				Level:   "error",
				Message: fmt.Sprintf("未识别的白板图元类型 (type=%q, kind=%q, shape=%q)。", asString(obj["type"]), asString(obj["kind"]), asString(obj["shape"])),
			})
			continue
		}

		switch cat {
		case "shape", "note", "container":
			if errMsg := checkPositiveDimIfPresent(obj, "w", "width"); errMsg != "" {
				findings = append(findings, Finding{File: entry.file, Level: "error", Message: errMsg})
			}
			if errMsg := checkPositiveDimIfPresent(obj, "h", "height"); errMsg != "" {
				findings = append(findings, Finding{File: entry.file, Level: "error", Message: errMsg})
			}
		case "image":
			src := firstNonEmptyString(obj, "src", "url", "href", "blob")
			if src == "" {
				findings = append(findings, Finding{
					File:    entry.file,
					Level:   "error",
					Message: "image 图元缺少非空的 src 图片地址。",
				})
			}
			if errMsg := checkPositiveDimIfPresent(obj, "w", "width"); errMsg != "" {
				findings = append(findings, Finding{File: entry.file, Level: "error", Message: errMsg})
			}
			if errMsg := checkPositiveDimIfPresent(obj, "h", "height"); errMsg != "" {
				findings = append(findings, Finding{File: entry.file, Level: "error", Message: errMsg})
			}
		case "arrow":
			if !hasValidArrowEndpoints(obj) {
				findings = append(findings, Finding{
					File:    entry.file,
					Level:   "error",
					Message: "arrow/line 连线图元缺少有效的起点或终点 (from/to)。",
				})
			}
		case "stroke":
			if !hasValidStrokeData(obj) {
				findings = append(findings, Finding{
					File:    entry.file,
					Level:   "error",
					Message: "stroke/freedraw 手绘笔迹缺少有效的 points 坐标点集或 path 路径。",
				})
			}
		}
	}

	return findings
}

func parseJSONObject(raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("内容为空")
	}
	var val any
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&val); err != nil {
		return nil, err
	}
	obj, ok := val.(map[string]any)
	if !ok || obj == nil {
		return nil, errors.New("顶层必须是 JSON 对象")
	}
	return obj, nil
}

func checkPositiveDimIfPresent(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		v, exists := obj[k]
		if !exists || v == nil {
			continue
		}
		num, ok := asFloat(v)
		if !ok || math.IsNaN(num) || math.IsInf(num, 0) || num <= 0 {
			return fmt.Sprintf("图元尺寸字段 %q 必须为正数。", k)
		}
	}
	return ""
}

func isEndpointValueValid(v any) bool {
	if v == nil {
		return false
	}
	switch e := v.(type) {
	case string:
		return strings.TrimSpace(e) != ""
	case []any:
		if len(e) < 2 {
			return false
		}
		_, ok1 := asFloat(e[0])
		_, ok2 := asFloat(e[1])
		return ok1 && ok2
	case map[string]any:
		if strings.TrimSpace(asString(e["id"])) != "" || strings.TrimSpace(asString(e["node"])) != "" {
			return true
		}
		_, ok1 := asFloat(e["x"])
		_, ok2 := asFloat(e["y"])
		return ok1 && ok2
	default:
		return false
	}
}

func hasValidArrowEndpoints(obj map[string]any) bool {
	fromVal := firstPresent(obj, "from", "start", "source")
	toVal := firstPresent(obj, "to", "end", "target")
	if fromVal != nil || toVal != nil {
		if fromVal != nil && !isEndpointValueValid(fromVal) {
			return false
		}
		if toVal != nil && !isEndpointValueValid(toVal) {
			return false
		}
		return fromVal != nil || toVal != nil
	}
	if pts, ok := obj["points"].([]any); ok && len(pts) >= 2 {
		return true
	}
	if _, ok1 := asFloat(obj["x1"]); ok1 {
		if _, ok2 := asFloat(obj["y1"]); ok2 {
			return true
		}
	}
	if _, ok1 := asFloat(obj["x"]); ok1 {
		if _, ok2 := asFloat(obj["y"]); ok2 {
			return true
		}
	}
	return false
}

func hasValidStrokeData(obj map[string]any) bool {
	if d := firstNonEmptyString(obj, "d", "path", "svgPath"); d != "" {
		return true
	}
	pts, ok := obj["points"].([]any)
	if !ok || len(pts) == 0 {
		return false
	}
	parsed := parseStrokePoints(pts)
	return len(parsed) >= 1
}

// ---------- Pure-Go Vector SVG Exporter ----------

type pt2 struct {
	X float64
	Y float64
}

type arrowEnd struct {
	NodeID string
	Side   string // "N" | "S" | "E" | "W" | ""
	Point  pt2
	IsNode bool
}

type parsedElem struct {
	ID          string
	Category    string // "container" | "shape" | "note" | "text" | "image" | "arrow" | "stroke"
	ShapeKind   string
	X, Y, W, H  float64
	Text        string
	Label       string
	Color       string
	Stroke      string
	StrokeWidth float64
	Dash        bool
	FontSize    float64
	Tilt        float64
	Src         string
	From        arrowEnd
	To          arrowEnd
	Route       string // "curved" | "orthogonal" | "straight"
	Head        string // "end" | "both" | "start" | "none"
	Points      []pt2
	RawPathD    string
}

type fillPalette struct {
	Fill   string
	Border string
	Text   string
}

var lightFillPalettes = map[string]fillPalette{
	"blue":   {Fill: "#E8F0FE", Border: "#4A77D4", Text: "#172B4D"},
	"green":  {Fill: "#E4F7EC", Border: "#2E8B57", Text: "#123824"},
	"yellow": {Fill: "#FFF7D6", Border: "#D9A326", Text: "#3D2E05"},
	"peach":  {Fill: "#FFEAD9", Border: "#D97742", Text: "#43200D"},
	"orange": {Fill: "#FFEAD9", Border: "#D97742", Text: "#43200D"},
	"pink":   {Fill: "#FCE8F1", Border: "#CE538B", Text: "#421429"},
	"purple": {Fill: "#EFE8FD", Border: "#7E57C2", Text: "#281847"},
	"white":  {Fill: "#FFFFFF", Border: "#94A3B8", Text: "#1A1C21"},
	"gray":   {Fill: "#F1F5F9", Border: "#94A3B8", Text: "#1E293B"},
	"grey":   {Fill: "#F1F5F9", Border: "#94A3B8", Text: "#1E293B"},
}

var inkColorMap = map[string]string{
	"ink":        "#1E293B",
	"terracotta": "#C96442",
	"blue":       "#335CBD",
	"green":      "#1F7A4C",
	"purple":     "#6D4AFF",
	"red":        "#DC3C3D",
	"orange":     "#D25F25",
	"yellow":     "#C88700",
	"pink":       "#CE447D",
	"gray":       "#64748B",
	"grey":       "#64748B",
}

func resolveFillPalette(colorName, customStroke, category string) fillPalette {
	c := strings.ToLower(strings.TrimSpace(colorName))
	if c == "" {
		switch category {
		case "note":
			c = "yellow"
		case "container":
			c = "white"
		default:
			c = "blue"
		}
	}
	pal, ok := lightFillPalettes[c]
	if !ok {
		if strings.HasPrefix(c, "#") && (len(c) == 4 || len(c) == 7) {
			pal = fillPalette{
				Fill:   c,
				Border: darkenHex(c, 0.28),
				Text:   "#1A1C21",
			}
		} else {
			pal = lightFillPalettes["blue"]
		}
	}
	if strings.TrimSpace(customStroke) != "" {
		pal.Border = resolveInkHex(customStroke, pal.Border)
	}
	return pal
}

func resolveInkHex(raw, fallback string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return fallback
	}
	if mapped, ok := inkColorMap[s]; ok {
		return mapped
	}
	if strings.HasPrefix(s, "#") && (len(s) == 4 || len(s) == 7) {
		return s
	}
	return fallback
}

func darkenHex(hexStr string, ratio float64) string {
	h := strings.TrimPrefix(hexStr, "#")
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	if len(h) != 6 {
		return "#475569"
	}
	rv, err1 := strconv.ParseInt(h[0:2], 16, 32)
	gv, err2 := strconv.ParseInt(h[2:4], 16, 32)
	bv, err3 := strconv.ParseInt(h[4:6], 16, 32)
	if err1 != nil || err2 != nil || err3 != nil {
		return "#475569"
	}
	scale := math.Max(0, math.Min(1, 1.0-ratio))
	return fmt.Sprintf("#%02x%02x%02x", int(float64(rv)*scale), int(float64(gv)*scale), int(float64(bv)*scale))
}

// ExportSVGFromRoot reads all db/**/*.json documents under absRoot and renders a standalone SVG.
func ExportSVGFromRoot(absRoot string) ([]byte, error) {
	dbDir := filepath.Join(absRoot, "db")
	docs := map[string]string{}
	err := filepath.WalkDir(dbDir, func(full string, ent fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") || strings.HasPrefix(ent.Name(), ".") {
			return nil
		}
		rel, rerr := filepath.Rel(dbDir, full)
		if rerr != nil {
			return nil
		}
		raw, rerr := os.ReadFile(full)
		if rerr != nil {
			return nil
		}
		key := strings.TrimSuffix(filepath.ToSlash(rel), ".json")
		docs[key] = string(raw)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ExportSVG(docs)
}

// ExportSVG renders a whiteboard document map into a clean, self-contained vector SVG file.
func ExportSVG(docs map[string]string) ([]byte, error) {
	norm := make(map[string]string, len(docs))
	for k, v := range docs {
		dk, _ := normalizeDocKey(k)
		if dk != "" {
			norm[dk] = v
		}
	}

	boardTitle := "Whiteboard"
	var metaOrder []string
	if metaRaw, ok := norm["board/meta"]; ok {
		if metaObj, err := parseJSONObject(metaRaw); err == nil {
			if t := strings.TrimSpace(asString(metaObj["title"])); t != "" {
				boardTitle = t
			}
			if arr, ok := metaObj["order"].([]any); ok {
				for _, item := range arr {
					if id := strings.TrimSpace(asString(item)); id != "" {
						metaOrder = append(metaOrder, id)
					}
				}
			}
		}
	}

	byID := map[string]*parsedElem{}
	var allIDs []string
	for dk, raw := range norm {
		if !strings.HasPrefix(dk, "elements/") {
			continue
		}
		id := strings.TrimPrefix(dk, "elements/")
		if id == "" || strings.Contains(id, "/") {
			continue
		}
		obj, err := parseJSONObject(raw)
		if err != nil || len(obj) == 0 {
			continue
		}
		el, ok := parseElementForRender(id, obj)
		if !ok {
			continue
		}
		byID[id] = el
		allIDs = append(allIDs, id)
	}
	sort.Strings(allIDs)

	// Build deterministic render order: containers in back, followed by meta.order + remaining sorted IDs.
	orderedIDs := buildRenderOrder(metaOrder, allIDs, byID)

	// Precompute arrow geometries & overall bounding box.
	type arrowGeom struct {
		pathD      string
		pStart     pt2
		pEnd       pt2
		angleStart float64
		angleEnd   float64
		mid        pt2
		minB, maxB pt2
	}
	arrowGeoms := map[string]arrowGeom{}

	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	expandBounds := func(x1, y1, x2, y2 float64) {
		if x1 < minX {
			minX = x1
		}
		if y1 < minY {
			minY = y1
		}
		if x2 > maxX {
			maxX = x2
		}
		if y2 > maxY {
			maxY = y2
		}
	}

	for _, id := range orderedIDs {
		el := byID[id]
		switch el.Category {
		case "container", "shape", "note", "image":
			expandBounds(el.X, el.Y, el.X+el.W, el.Y+el.H)
		case "text":
			lines := strings.Split(strings.ReplaceAll(el.Text, "\r\n", "\n"), "\n")
			maxCols := 4.0
			for _, ln := range lines {
				c := displayWidthUnits(ln)
				if c > maxCols {
					maxCols = c
				}
			}
			estW := math.Max(el.W, maxCols*el.FontSize*0.62+16)
			estH := math.Max(el.H, float64(len(lines))*el.FontSize*1.42+12)
			expandBounds(el.X, el.Y, el.X+estW, el.Y+estH)
		case "stroke":
			if len(el.Points) > 0 {
				for _, p := range el.Points {
					expandBounds(p.X-el.StrokeWidth, p.Y-el.StrokeWidth, p.X+el.StrokeWidth, p.Y+el.StrokeWidth)
				}
			} else {
				expandBounds(el.X, el.Y, el.X+math.Max(40, el.W), el.Y+math.Max(40, el.H))
			}
		case "arrow":
			ag := computeArrowGeometry(el, byID)
			arrowGeoms[id] = ag
			expandBounds(ag.minB.X, ag.minB.Y, ag.maxB.X, ag.maxB.Y)
		}
	}

	if math.IsInf(minX, 1) || math.IsInf(maxX, -1) {
		minX, minY, maxX, maxY = 0, 0, 960, 540
	}
	const pad = 56.0
	vbX := math.Floor(minX - pad)
	vbY := math.Floor(minY - pad)
	vbW := math.Ceil((maxX - minX) + pad*2)
	vbH := math.Ceil((maxY - minY) + pad*2)
	if vbW < 320 {
		vbW = 320
	}
	if vbH < 200 {
		vbH = 200
	}

	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	fmt.Fprintf(&buf, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="%s %s %s %s" width="%s" height="%s" font-family="Inter, -apple-system, BlinkMacSystemFont, 'PingFang SC', 'Hiragino Sans GB', 'Microsoft YaHei', sans-serif">`+"\n",
		fmtNum(vbX), fmtNum(vbY), fmtNum(vbW), fmtNum(vbH), fmtNum(vbW), fmtNum(vbH))
	fmt.Fprintf(&buf, "  <title>%s</title>\n", html.EscapeString(boardTitle))
	buf.WriteString(`  <defs>
    <pattern id="wb-dot-grid" width="24" height="24" patternUnits="userSpaceOnUse">
      <circle cx="12" cy="12" r="1.15" fill="#CBD5E1" fill-opacity="0.72" />
    </pattern>
    <filter id="wb-card-shadow" x="-12%" y="-12%" width="124%" height="128%">
      <feDropShadow dx="0" dy="3" stdDeviation="4" flood-color="#0F172A" flood-opacity="0.08" />
    </filter>
    <filter id="wb-note-shadow" x="-14%" y="-14%" width="128%" height="132%">
      <feDropShadow dx="0" dy="5" stdDeviation="6" flood-color="#0F172A" flood-opacity="0.12" />
    </filter>
  </defs>` + "\n")

	fmt.Fprintf(&buf, `  <rect x="%s" y="%s" width="%s" height="%s" fill="#F8F9FC" />`+"\n",
		fmtNum(vbX), fmtNum(vbY), fmtNum(vbW), fmtNum(vbH))
	fmt.Fprintf(&buf, `  <rect x="%s" y="%s" width="%s" height="%s" fill="url(#wb-dot-grid)" />`+"\n",
		fmtNum(vbX), fmtNum(vbY), fmtNum(vbW), fmtNum(vbH))

	for _, id := range orderedIDs {
		el := byID[id]
		escID := html.EscapeString(id)
		fmt.Fprintf(&buf, `  <g id="node-%s" data-node-id="%s" data-element-id="%s" data-type="%s">`+"\n",
			escID, escID, escID, html.EscapeString(el.Category))

		switch el.Category {
		case "container":
			renderContainerSVG(&buf, el)
		case "shape":
			renderShapeSVG(&buf, el)
		case "note":
			renderNoteSVG(&buf, el)
		case "text":
			renderTextElementSVG(&buf, el)
		case "image":
			renderImageSVG(&buf, el)
		case "stroke":
			renderStrokeSVG(&buf, el)
		case "arrow":
			renderArrowSVG(&buf, el, arrowGeoms[id])
		}

		buf.WriteString("  </g>\n")
	}

	buf.WriteString("</svg>\n")
	return buf.Bytes(), nil
}

func buildRenderOrder(metaOrder []string, allIDs []string, byID map[string]*parsedElem) []string {
	seen := make(map[string]bool, len(allIDs))
	var base []string
	for _, id := range metaOrder {
		if _, exists := byID[id]; exists && !seen[id] {
			seen[id] = true
			base = append(base, id)
		}
	}
	for _, id := range allIDs {
		if !seen[id] {
			seen[id] = true
			base = append(base, id)
		}
	}
	// Keep containers behind non-container nodes so group frames never obscure enclosed nodes.
	var containers, middle, foreground []string
	for _, id := range base {
		cat := byID[id].Category
		switch cat {
		case "container":
			containers = append(containers, id)
		case "arrow":
			foreground = append(foreground, id)
		default:
			middle = append(middle, id)
		}
	}
	out := make([]string, 0, len(base))
	out = append(out, containers...)
	out = append(out, middle...)
	out = append(out, foreground...)
	return out
}

func parseElementForRender(id string, obj map[string]any) (*parsedElem, bool) {
	cat, sk, ok := classifyElementCategory(obj)
	if !ok {
		return nil, false
	}
	el := &parsedElem{
		ID:        id,
		Category:  cat,
		ShapeKind: sk,
		X:         firstFloat(obj, 100, "x", "left"),
		Y:         firstFloat(obj, 100, "y", "top"),
		W:         firstFloat(obj, defaultWidthFor(cat), "w", "width"),
		H:         firstFloat(obj, defaultHeightFor(cat), "h", "height"),
		Text:      firstNonEmptyString(obj, "text", "content", "title"),
		Label:     firstNonEmptyString(obj, "label"),
		Color:     firstNonEmptyString(obj, "color", "fill", "background"),
		Stroke:    firstNonEmptyString(obj, "stroke", "borderColor", "strokeColor"),
		Dash:      firstBool(obj, "dash", "dashed"),
		Tilt:      firstFloat(obj, 0, "tilt", "rotation", "angle"),
		Src:       firstNonEmptyString(obj, "src", "url", "href"),
	}
	if el.Text == "" && cat != "arrow" {
		el.Text = el.Label
	}
	if cat == "arrow" && el.Label == "" {
		el.Label = firstNonEmptyString(obj, "text")
	}
	if el.W <= 4 {
		el.W = defaultWidthFor(cat)
	}
	if el.H <= 4 {
		el.H = defaultHeightFor(cat)
	}

	sw := firstFloat(obj, 0, "strokeWidth", "lineWidth")
	if sw <= 0 {
		switch cat {
		case "stroke":
			sw = 3.0
		case "arrow":
			sw = 2.2
		default:
			sw = 1.75
		}
	}
	el.StrokeWidth = sw
	el.FontSize = parseFontSize(obj, cat)

	if cat == "arrow" {
		fromRaw := firstPresent(obj, "from", "start", "source")
		toRaw := firstPresent(obj, "to", "end", "target")
		el.From = parseArrowEndpoint(fromRaw, asString(obj["fromSide"]), pt2{X: firstFloat(obj, 80, "x1", "x"), Y: firstFloat(obj, 80, "y1", "y")})
		el.To = parseArrowEndpoint(toRaw, asString(obj["toSide"]), pt2{X: firstFloat(obj, el.From.Point.X+140, "x2"), Y: firstFloat(obj, el.From.Point.Y, "y2")})
		if fromRaw == nil && toRaw == nil {
			if pts, ok := obj["points"].([]any); ok {
				parsedPts := parseStrokePoints(pts)
				if len(parsedPts) >= 2 {
					el.From = arrowEnd{Point: parsedPts[0]}
					el.To = arrowEnd{Point: parsedPts[len(parsedPts)-1]}
				}
			}
		}
		route := strings.ToLower(strings.TrimSpace(firstNonEmptyString(obj, "route", "routing", "curve", "style")))
		switch route {
		case "orthogonal", "elbow", "manhattan", "step":
			el.Route = "orthogonal"
		case "straight", "direct", "line":
			el.Route = "straight"
		default:
			el.Route = "curved"
		}
		head := strings.ToLower(strings.TrimSpace(asString(obj["head"])))
		if head == "" {
			if sk == "line" {
				head = "none"
			} else {
				head = "end"
			}
		}
		el.Head = head
		if el.Color == "" {
			el.Color = "ink"
		}
	}

	if cat == "stroke" {
		el.RawPathD = firstNonEmptyString(obj, "d", "path", "svgPath")
		if pts, ok := obj["points"].([]any); ok {
			el.Points = parseStrokePoints(pts)
		}
		if el.Color == "" {
			el.Color = firstNonEmptyString(obj, "stroke", "ink")
			if el.Color == "" {
				el.Color = "ink"
			}
		}
	}

	return el, true
}

func defaultWidthFor(cat string) float64 {
	switch cat {
	case "container":
		return 520
	case "note":
		return 200
	case "image":
		return 280
	case "text":
		return 180
	default:
		return 210
	}
}

func defaultHeightFor(cat string) float64 {
	switch cat {
	case "container":
		return 320
	case "note":
		return 160
	case "image":
		return 190
	case "text":
		return 36
	default:
		return 88
	}
}

func parseFontSize(obj map[string]any, cat string) float64 {
	for _, k := range []string{"fontSize", "size"} {
		v, exists := obj[k]
		if !exists || v == nil {
			continue
		}
		if f, ok := asFloat(v); ok && f >= 8 && f <= 120 {
			return f
		}
		switch strings.ToLower(strings.TrimSpace(asString(v))) {
		case "xs":
			return 12
		case "sm", "small":
			return 13
		case "md", "body", "normal":
			return 15
		case "lg", "large":
			return 20
		case "xl", "title", "h1":
			return 28
		}
	}
	switch cat {
	case "text":
		return 18
	case "container":
		return 13.5
	case "note":
		return 14
	default:
		return 14.5
	}
}

func parseArrowEndpoint(v any, explicitSide string, fallback pt2) arrowEnd {
	side := normalizePortSide(explicitSide)
	switch e := v.(type) {
	case string:
		id := strings.TrimSpace(e)
		if id != "" {
			return arrowEnd{NodeID: id, Side: side, IsNode: true}
		}
	case []any:
		if len(e) >= 2 {
			x, ok1 := asFloat(e[0])
			y, ok2 := asFloat(e[1])
			if ok1 && ok2 {
				return arrowEnd{Point: pt2{X: x, Y: y}}
			}
		}
	case map[string]any:
		id := firstNonEmptyString(e, "id", "node", "element")
		if s := normalizePortSide(firstNonEmptyString(e, "side", "port", "anchor")); s != "" {
			side = s
		}
		if id != "" {
			return arrowEnd{NodeID: id, Side: side, IsNode: true}
		}
		x, ok1 := asFloat(e["x"])
		y, ok2 := asFloat(e["y"])
		if ok1 && ok2 {
			return arrowEnd{Point: pt2{X: x, Y: y}}
		}
	}
	return arrowEnd{Point: fallback}
}

func normalizePortSide(s string) string {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "N", "TOP", "UP":
		return "N"
	case "S", "BOTTOM", "DOWN":
		return "S"
	case "E", "RIGHT":
		return "E"
	case "W", "LEFT":
		return "W"
	default:
		return ""
	}
}

func parseStrokePoints(raw []any) []pt2 {
	out := make([]pt2, 0, len(raw))
	for _, item := range raw {
		switch p := item.(type) {
		case []any:
			if len(p) >= 2 {
				x, ok1 := asFloat(p[0])
				y, ok2 := asFloat(p[1])
				if ok1 && ok2 {
					out = append(out, pt2{X: x, Y: y})
				}
			}
		case map[string]any:
			x, ok1 := asFloat(p["x"])
			y, ok2 := asFloat(p["y"])
			if ok1 && ok2 {
				out = append(out, pt2{X: x, Y: y})
			}
		}
	}
	return out
}

func nodePortPoint(node *parsedElem, side string) pt2 {
	cx := node.X + node.W*0.5
	cy := node.Y + node.H*0.5
	switch side {
	case "N":
		return pt2{X: cx, Y: node.Y}
	case "S":
		return pt2{X: cx, Y: node.Y + node.H}
	case "W":
		return pt2{X: node.X, Y: cy}
	default: // "E"
		return pt2{X: node.X + node.W, Y: cy}
	}
}

func sideNormal(side string) pt2 {
	switch side {
	case "N":
		return pt2{X: 0, Y: -1}
	case "S":
		return pt2{X: 0, Y: 1}
	case "W":
		return pt2{X: -1, Y: 0}
	case "E":
		return pt2{X: 1, Y: 0}
	default:
		return pt2{X: 0, Y: 0}
	}
}

func autoChoosePorts(fromNode, toNode *parsedElem, fromPt, toPt pt2, fromSide, toSide string) (string, string) {
	c1 := fromPt
	if fromNode != nil {
		c1 = pt2{X: fromNode.X + fromNode.W*0.5, Y: fromNode.Y + fromNode.H*0.5}
	}
	c2 := toPt
	if toNode != nil {
		c2 = pt2{X: toNode.X + toNode.W*0.5, Y: toNode.Y + toNode.H*0.5}
	}
	dx := c2.X - c1.X
	dy := c2.Y - c1.Y

	if fromNode != nil && fromSide == "" {
		if math.Abs(dx) >= math.Abs(dy)*0.85 {
			if dx >= 0 {
				fromSide = "E"
			} else {
				fromSide = "W"
			}
		} else {
			if dy >= 0 {
				fromSide = "S"
			} else {
				fromSide = "N"
			}
		}
	}
	if toNode != nil && toSide == "" {
		if math.Abs(dx) >= math.Abs(dy)*0.85 {
			if dx >= 0 {
				toSide = "W"
			} else {
				toSide = "E"
			}
		} else {
			if dy >= 0 {
				toSide = "N"
			} else {
				toSide = "S"
			}
		}
	}
	return fromSide, toSide
}

func computeArrowGeometry(el *parsedElem, byID map[string]*parsedElem) struct {
	pathD      string
	pStart     pt2
	pEnd       pt2
	angleStart float64
	angleEnd   float64
	mid        pt2
	minB, maxB pt2
} {
	var res struct {
		pathD      string
		pStart     pt2
		pEnd       pt2
		angleStart float64
		angleEnd   float64
		mid        pt2
		minB, maxB pt2
	}

	var fromNode, toNode *parsedElem
	if el.From.IsNode {
		fromNode = byID[el.From.NodeID]
	}
	if el.To.IsNode {
		toNode = byID[el.To.NodeID]
	}
	fSide, tSide := autoChoosePorts(fromNode, toNode, el.From.Point, el.To.Point, el.From.Side, el.To.Side)

	p1 := el.From.Point
	if fromNode != nil {
		p1 = nodePortPoint(fromNode, fSide)
	}
	p2 := el.To.Point
	if toNode != nil {
		p2 = nodePortPoint(toNode, tSide)
	}

	res.pStart = p1
	res.pEnd = p2
	res.minB = pt2{X: math.Min(p1.X, p2.X) - 20, Y: math.Min(p1.Y, p2.Y) - 20}
	res.maxB = pt2{X: math.Max(p1.X, p2.X) + 20, Y: math.Max(p1.Y, p2.Y) + 20}
	grow := func(p pt2) {
		if p.X-24 < res.minB.X {
			res.minB.X = p.X - 24
		}
		if p.Y-24 < res.minB.Y {
			res.minB.Y = p.Y - 24
		}
		if p.X+24 > res.maxB.X {
			res.maxB.X = p.X + 24
		}
		if p.Y+24 > res.maxB.Y {
			res.maxB.Y = p.Y + 24
		}
	}

	switch el.Route {
	case "straight":
		res.pathD = fmt.Sprintf("M %s %s L %s %s", fmtNum(p1.X), fmtNum(p1.Y), fmtNum(p2.X), fmtNum(p2.Y))
		res.mid = pt2{X: (p1.X + p2.X) * 0.5, Y: (p1.Y + p2.Y) * 0.5}
		res.angleEnd = math.Atan2(p2.Y-p1.Y, p2.X-p1.X)
		res.angleStart = math.Atan2(p1.Y-p2.Y, p1.X-p2.X)

	case "orthogonal":
		pts := buildOrthogonalWaypoints(p1, p2, fSide, tSide)
		for _, wp := range pts {
			grow(wp)
		}
		res.pathD = roundedPolylinePath(pts, 10)
		res.mid = polylineMidpoint(pts)
		if len(pts) >= 2 {
			a := pts[len(pts)-2]
			b := pts[len(pts)-1]
			res.angleEnd = math.Atan2(b.Y-a.Y, b.X-a.X)
			res.angleStart = math.Atan2(pts[0].Y-pts[1].Y, pts[0].X-pts[1].X)
		}

	default: // "curved"
		dist := math.Hypot(p2.X-p1.X, p2.Y-p1.Y)
		pull := math.Max(36, math.Min(160, dist*0.42))
		n1 := sideNormal(fSide)
		n2 := sideNormal(tSide)
		if n1.X == 0 && n1.Y == 0 {
			if math.Abs(p2.X-p1.X) >= math.Abs(p2.Y-p1.Y) {
				if p2.X >= p1.X {
					n1.X = 1
				} else {
					n1.X = -1
				}
			} else {
				if p2.Y >= p1.Y {
					n1.Y = 1
				} else {
					n1.Y = -1
				}
			}
		}
		if n2.X == 0 && n2.Y == 0 {
			n2 = pt2{X: -n1.X, Y: -n1.Y}
		}
		c1 := pt2{X: p1.X + n1.X*pull, Y: p1.Y + n1.Y*pull}
		c2 := pt2{X: p2.X + n2.X*pull, Y: p2.Y + n2.Y*pull}
		grow(c1)
		grow(c2)
		res.pathD = fmt.Sprintf("M %s %s C %s %s, %s %s, %s %s",
			fmtNum(p1.X), fmtNum(p1.Y), fmtNum(c1.X), fmtNum(c1.Y), fmtNum(c2.X), fmtNum(c2.Y), fmtNum(p2.X), fmtNum(p2.Y))
		res.mid = pt2{
			X: 0.125*p1.X + 0.375*c1.X + 0.375*c2.X + 0.125*p2.X,
			Y: 0.125*p1.Y + 0.375*c1.Y + 0.375*c2.Y + 0.125*p2.Y,
		}
		txEnd := p2.X - c2.X
		tyEnd := p2.Y - c2.Y
		if math.Hypot(txEnd, tyEnd) < 1e-3 {
			txEnd, tyEnd = p2.X-p1.X, p2.Y-p1.Y
		}
		res.angleEnd = math.Atan2(tyEnd, txEnd)

		txStart := p1.X - c1.X
		tyStart := p1.Y - c1.Y
		if math.Hypot(txStart, tyStart) < 1e-3 {
			txStart, tyStart = p1.X-p2.X, p1.Y-p2.Y
		}
		res.angleStart = math.Atan2(tyStart, txStart)
	}

	if el.Label != "" {
		lw := displayWidthUnits(el.Label)*7.5 + 24
		grow(pt2{X: res.mid.X - lw*0.5, Y: res.mid.Y - 16})
		grow(pt2{X: res.mid.X + lw*0.5, Y: res.mid.Y + 16})
	}
	return res
}

func buildOrthogonalWaypoints(p1, p2 pt2, fSide, tSide string) []pt2 {
	const stub = 26.0
	n1 := sideNormal(fSide)
	n2 := sideNormal(tSide)
	if n1.X == 0 && n1.Y == 0 {
		if math.Abs(p2.X-p1.X) >= math.Abs(p2.Y-p1.Y) {
			if p2.X >= p1.X {
				n1.X = 1
			} else {
				n1.X = -1
			}
		} else {
			if p2.Y >= p1.Y {
				n1.Y = 1
			} else {
				n1.Y = -1
			}
		}
	}
	if n2.X == 0 && n2.Y == 0 {
		n2 = pt2{X: -n1.X, Y: -n1.Y}
	}

	s1 := pt2{X: p1.X + n1.X*stub, Y: p1.Y + n1.Y*stub}
	s2 := pt2{X: p2.X + n2.X*stub, Y: p2.Y + n2.Y*stub}

	var raw []pt2
	raw = append(raw, p1)
	if n1.X != 0 && n2.X != 0 {
		midX := (s1.X + s2.X) * 0.5
		if (n1.X > 0 && p2.X >= p1.X) || (n1.X < 0 && p2.X <= p1.X) {
			midX = (p1.X + p2.X) * 0.5
		}
		raw = append(raw, pt2{X: midX, Y: p1.Y}, pt2{X: midX, Y: p2.Y})
	} else if n1.Y != 0 && n2.Y != 0 {
		midY := (s1.Y + s2.Y) * 0.5
		if (n1.Y > 0 && p2.Y >= p1.Y) || (n1.Y < 0 && p2.Y <= p1.Y) {
			midY = (p1.Y + p2.Y) * 0.5
		}
		raw = append(raw, pt2{X: p1.X, Y: midY}, pt2{X: p2.X, Y: midY})
	} else if n1.X != 0 {
		raw = append(raw, pt2{X: p2.X, Y: p1.Y})
	} else {
		raw = append(raw, pt2{X: p1.X, Y: p2.Y})
	}
	raw = append(raw, p2)

	// Deduplicate near-identical consecutive points.
	clean := make([]pt2, 0, len(raw))
	for _, p := range raw {
		if len(clean) == 0 || math.Hypot(p.X-clean[len(clean)-1].X, p.Y-clean[len(clean)-1].Y) > 0.5 {
			clean = append(clean, p)
		}
	}
	if len(clean) < 2 {
		return []pt2{p1, p2}
	}
	return clean
}

func roundedPolylinePath(pts []pt2, radius float64) string {
	if len(pts) == 0 {
		return ""
	}
	if len(pts) == 1 {
		return fmt.Sprintf("M %s %s", fmtNum(pts[0].X), fmtNum(pts[0].Y))
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "M %s %s", fmtNum(pts[0].X), fmtNum(pts[0].Y))
	for i := 1; i < len(pts)-1; i++ {
		prev := pts[i-1]
		cur := pts[i]
		next := pts[i+1]
		d1 := math.Hypot(cur.X-prev.X, cur.Y-prev.Y)
		d2 := math.Hypot(next.X-cur.X, next.Y-cur.Y)
		r := math.Min(radius, math.Min(d1*0.45, d2*0.45))
		if r < 1.0 {
			fmt.Fprintf(&sb, " L %s %s", fmtNum(cur.X), fmtNum(cur.Y))
			continue
		}
		inPt := pt2{
			X: cur.X - (cur.X-prev.X)/d1*r,
			Y: cur.Y - (cur.Y-prev.Y)/d1*r,
		}
		outPt := pt2{
			X: cur.X + (next.X-cur.X)/d2*r,
			Y: cur.Y + (next.Y-cur.Y)/d2*r,
		}
		fmt.Fprintf(&sb, " L %s %s Q %s %s %s %s",
			fmtNum(inPt.X), fmtNum(inPt.Y), fmtNum(cur.X), fmtNum(cur.Y), fmtNum(outPt.X), fmtNum(outPt.Y))
	}
	last := pts[len(pts)-1]
	fmt.Fprintf(&sb, " L %s %s", fmtNum(last.X), fmtNum(last.Y))
	return sb.String()
}

func polylineMidpoint(pts []pt2) pt2 {
	if len(pts) == 0 {
		return pt2{}
	}
	if len(pts) == 1 {
		return pts[0]
	}
	total := 0.0
	segs := make([]float64, len(pts)-1)
	for i := 0; i < len(pts)-1; i++ {
		segs[i] = math.Hypot(pts[i+1].X-pts[i].X, pts[i+1].Y-pts[i].Y)
		total += segs[i]
	}
	if total <= 1e-6 {
		return pts[0]
	}
	half := total * 0.5
	acc := 0.0
	for i, sl := range segs {
		if acc+sl >= half && sl > 0 {
			t := (half - acc) / sl
			return pt2{
				X: pts[i].X + (pts[i+1].X-pts[i].X)*t,
				Y: pts[i].Y + (pts[i+1].Y-pts[i].Y)*t,
			}
		}
		acc += sl
	}
	return pts[len(pts)-1]
}

// ---------- SVG Element Renderers ----------

func renderContainerSVG(buf *bytes.Buffer, el *parsedElem) {
	pal := resolveFillPalette(el.Color, el.Stroke, "container")
	dashAttr := ` stroke-dasharray="6 4"`
	if !el.Dash && el.Color != "" && el.Color != "white" {
		dashAttr = ""
	}
	fmt.Fprintf(buf, `    <rect x="%s" y="%s" width="%s" height="%s" rx="14" fill="%s" fill-opacity="0.52" stroke="%s" stroke-width="%s"%s />`+"\n",
		fmtNum(el.X), fmtNum(el.Y), fmtNum(el.W), fmtNum(el.H),
		pal.Fill, pal.Border, fmtNum(el.StrokeWidth), dashAttr)
	if strings.TrimSpace(el.Text) != "" {
		lbl := strings.TrimSpace(strings.Split(el.Text, "\n")[0])
		pillW := math.Min(el.W-20, displayWidthUnits(lbl)*el.FontSize*0.60+24)
		if pillW < 56 {
			pillW = 56
		}
		fmt.Fprintf(buf, `    <rect x="%s" y="%s" width="%s" height="26" rx="7" fill="%s" stroke="%s" stroke-width="1.2" />`+"\n",
			fmtNum(el.X+12), fmtNum(el.Y+10), fmtNum(pillW), pal.Fill, pal.Border)
		fmt.Fprintf(buf, `    <text x="%s" y="%s" fill="%s" font-size="%s" font-weight="600">%s</text>`+"\n",
			fmtNum(el.X+22), fmtNum(el.Y+27), pal.Text, fmtNum(el.FontSize), html.EscapeString(lbl))
	}
}

func renderShapeSVG(buf *bytes.Buffer, el *parsedElem) {
	pal := resolveFillPalette(el.Color, el.Stroke, "shape")
	dashAttr := ""
	if el.Dash {
		dashAttr = ` stroke-dasharray="6 4"`
	}
	x, y, w, h := el.X, el.Y, el.W, el.H
	cx, cy := x+w*0.5, y+h*0.5

	switch el.ShapeKind {
	case "ellipse":
		fmt.Fprintf(buf, `    <ellipse cx="%s" cy="%s" rx="%s" ry="%s" fill="%s" stroke="%s" stroke-width="%s"%s filter="url(#wb-card-shadow)" />`+"\n",
			fmtNum(cx), fmtNum(cy), fmtNum(w*0.5), fmtNum(h*0.5), pal.Fill, pal.Border, fmtNum(el.StrokeWidth), dashAttr)
	case "diamond":
		pts := fmt.Sprintf("%s,%s %s,%s %s,%s %s,%s",
			fmtNum(cx), fmtNum(y), fmtNum(x+w), fmtNum(cy), fmtNum(cx), fmtNum(y+h), fmtNum(x), fmtNum(cy))
		fmt.Fprintf(buf, `    <polygon points="%s" fill="%s" stroke="%s" stroke-width="%s" stroke-linejoin="round"%s filter="url(#wb-card-shadow)" />`+"\n",
			pts, pal.Fill, pal.Border, fmtNum(el.StrokeWidth), dashAttr)
	case "hexagon":
		inset := math.Min(w*0.22, 32)
		pts := fmt.Sprintf("%s,%s %s,%s %s,%s %s,%s %s,%s %s,%s",
			fmtNum(x+inset), fmtNum(y), fmtNum(x+w-inset), fmtNum(y),
			fmtNum(x+w), fmtNum(cy), fmtNum(x+w-inset), fmtNum(y+h),
			fmtNum(x+inset), fmtNum(y+h), fmtNum(x), fmtNum(cy))
		fmt.Fprintf(buf, `    <polygon points="%s" fill="%s" stroke="%s" stroke-width="%s" stroke-linejoin="round"%s filter="url(#wb-card-shadow)" />`+"\n",
			pts, pal.Fill, pal.Border, fmtNum(el.StrokeWidth), dashAttr)
	case "parallelogram":
		skew := math.Min(w*0.18, 28)
		pts := fmt.Sprintf("%s,%s %s,%s %s,%s %s,%s",
			fmtNum(x+skew), fmtNum(y), fmtNum(x+w), fmtNum(y),
			fmtNum(x+w-skew), fmtNum(y+h), fmtNum(x), fmtNum(y+h))
		fmt.Fprintf(buf, `    <polygon points="%s" fill="%s" stroke="%s" stroke-width="%s" stroke-linejoin="round"%s filter="url(#wb-card-shadow)" />`+"\n",
			pts, pal.Fill, pal.Border, fmtNum(el.StrokeWidth), dashAttr)
	case "cylinder":
		ry := math.Min(16, h*0.18)
		bodyD := fmt.Sprintf("M %s %s L %s %s A %s %s 0 0 0 %s %s L %s %s A %s %s 0 0 0 %s %s Z",
			fmtNum(x), fmtNum(y+ry),
			fmtNum(x), fmtNum(y+h-ry),
			fmtNum(w*0.5), fmtNum(ry), fmtNum(x+w), fmtNum(y+h-ry),
			fmtNum(x+w), fmtNum(y+ry),
			fmtNum(w*0.5), fmtNum(ry), fmtNum(x), fmtNum(y+ry))
		fmt.Fprintf(buf, `    <path d="%s" fill="%s" stroke="%s" stroke-width="%s"%s filter="url(#wb-card-shadow)" />`+"\n",
			bodyD, pal.Fill, pal.Border, fmtNum(el.StrokeWidth), dashAttr)
		fmt.Fprintf(buf, `    <ellipse cx="%s" cy="%s" rx="%s" ry="%s" fill="%s" stroke="%s" stroke-width="%s"%s />`+"\n",
			fmtNum(cx), fmtNum(y+ry), fmtNum(w*0.5), fmtNum(ry), pal.Fill, pal.Border, fmtNum(el.StrokeWidth), dashAttr)
	case "triangle":
		pts := fmt.Sprintf("%s,%s %s,%s %s,%s",
			fmtNum(cx), fmtNum(y), fmtNum(x+w), fmtNum(y+h), fmtNum(x), fmtNum(y+h))
		fmt.Fprintf(buf, `    <polygon points="%s" fill="%s" stroke="%s" stroke-width="%s" stroke-linejoin="round"%s filter="url(#wb-card-shadow)" />`+"\n",
			pts, pal.Fill, pal.Border, fmtNum(el.StrokeWidth), dashAttr)
	case "pill":
		r := math.Min(w, h) * 0.5
		fmt.Fprintf(buf, `    <rect x="%s" y="%s" width="%s" height="%s" rx="%s" fill="%s" stroke="%s" stroke-width="%s"%s filter="url(#wb-card-shadow)" />`+"\n",
			fmtNum(x), fmtNum(y), fmtNum(w), fmtNum(h), fmtNum(r), pal.Fill, pal.Border, fmtNum(el.StrokeWidth), dashAttr)
	case "rounded":
		fmt.Fprintf(buf, `    <rect x="%s" y="%s" width="%s" height="%s" rx="16" fill="%s" stroke="%s" stroke-width="%s"%s filter="url(#wb-card-shadow)" />`+"\n",
			fmtNum(x), fmtNum(y), fmtNum(w), fmtNum(h), pal.Fill, pal.Border, fmtNum(el.StrokeWidth), dashAttr)
	default: // "rect"
		fmt.Fprintf(buf, `    <rect x="%s" y="%s" width="%s" height="%s" rx="7" fill="%s" stroke="%s" stroke-width="%s"%s filter="url(#wb-card-shadow)" />`+"\n",
			fmtNum(x), fmtNum(y), fmtNum(w), fmtNum(h), pal.Fill, pal.Border, fmtNum(el.StrokeWidth), dashAttr)
	}

	if strings.TrimSpace(el.Text) != "" {
		innerW := w - 28
		if el.ShapeKind == "diamond" {
			innerW = w*0.62 - 12
		}
		lines := wrapTextLines(el.Text, innerW, el.FontSize)
		renderCenteredTextLines(buf, cx, cy, lines, el.FontSize, pal.Text, "500")
	}
}

func renderNoteSVG(buf *bytes.Buffer, el *parsedElem) {
	pal := resolveFillPalette(el.Color, el.Stroke, "note")
	x, y, w, h := el.X, el.Y, el.W, el.H
	cx, cy := x+w*0.5, y+h*0.5
	openTransform := ""
	closeTransform := ""
	if math.Abs(el.Tilt) > 0.05 {
		openTransform = fmt.Sprintf(`    <g transform="rotate(%s %s %s)">`+"\n", fmtNum(el.Tilt), fmtNum(cx), fmtNum(cy))
		closeTransform = "    </g>\n"
	}
	buf.WriteString(openTransform)

	const fold = 18.0
	bodyD := fmt.Sprintf("M %s %s L %s %s L %s %s L %s %s L %s %s Z",
		fmtNum(x), fmtNum(y),
		fmtNum(x+w-fold), fmtNum(y),
		fmtNum(x+w), fmtNum(y+fold),
		fmtNum(x+w), fmtNum(y+h),
		fmtNum(x), fmtNum(y+h))
	foldD := fmt.Sprintf("M %s %s L %s %s L %s %s Z",
		fmtNum(x+w-fold), fmtNum(y),
		fmtNum(x+w-fold), fmtNum(y+fold),
		fmtNum(x+w), fmtNum(y+fold))

	fmt.Fprintf(buf, `    <path d="%s" fill="%s" stroke="%s" stroke-width="1.4" stroke-linejoin="round" filter="url(#wb-note-shadow)" />`+"\n",
		bodyD, pal.Fill, pal.Border)
	fmt.Fprintf(buf, `    <path d="%s" fill="%s" fill-opacity="0.28" stroke="%s" stroke-width="1.2" stroke-linejoin="round" />`+"\n",
		foldD, pal.Border, pal.Border)

	if strings.TrimSpace(el.Text) != "" {
		lines := wrapTextLines(el.Text, w-30, el.FontSize)
		lineH := el.FontSize * 1.45
		startY := y + 28
		fmt.Fprintf(buf, `    <text x="%s" y="%s" fill="%s" font-size="%s">`+"\n",
			fmtNum(x+16), fmtNum(startY), pal.Text, fmtNum(el.FontSize))
		for idx, ln := range lines {
			if startY+float64(idx)*lineH > y+h-10 {
				break
			}
			weight := "400"
			if idx == 0 && len(lines) > 1 {
				weight = "600"
			}
			fmt.Fprintf(buf, `      <tspan x="%s" y="%s" font-weight="%s">%s</tspan>`+"\n",
				fmtNum(x+16), fmtNum(startY+float64(idx)*lineH), weight, html.EscapeString(ln))
		}
		buf.WriteString("    </text>\n")
	}
	buf.WriteString(closeTransform)
}

func renderTextElementSVG(buf *bytes.Buffer, el *parsedElem) {
	if strings.TrimSpace(el.Text) == "" {
		return
	}
	col := resolveInkHex(el.Color, "#1A1C21")
	lines := strings.Split(strings.ReplaceAll(el.Text, "\r\n", "\n"), "\n")
	lineH := el.FontSize * 1.38
	weight := "500"
	if el.FontSize >= 22 {
		weight = "700"
	}
	startY := el.Y + el.FontSize
	fmt.Fprintf(buf, `    <text x="%s" y="%s" fill="%s" font-size="%s" font-weight="%s">`+"\n",
		fmtNum(el.X), fmtNum(startY), col, fmtNum(el.FontSize), weight)
	for i, ln := range lines {
		fmt.Fprintf(buf, `      <tspan x="%s" y="%s">%s</tspan>`+"\n",
			fmtNum(el.X), fmtNum(startY+float64(i)*lineH), html.EscapeString(ln))
	}
	buf.WriteString("    </text>\n")
}

func renderImageSVG(buf *bytes.Buffer, el *parsedElem) {
	clipID := "clip-" + sanitizeXMLID(el.ID)
	fmt.Fprintf(buf, `    <clipPath id="%s"><rect x="%s" y="%s" width="%s" height="%s" rx="10" /></clipPath>`+"\n",
		clipID, fmtNum(el.X), fmtNum(el.Y), fmtNum(el.W), fmtNum(el.H))
	fmt.Fprintf(buf, `    <rect x="%s" y="%s" width="%s" height="%s" rx="10" fill="#FFFFFF" stroke="#CBD5E1" stroke-width="1.5" filter="url(#wb-card-shadow)" />`+"\n",
		fmtNum(el.X), fmtNum(el.Y), fmtNum(el.W), fmtNum(el.H))
	fmt.Fprintf(buf, `    <image href="%s" x="%s" y="%s" width="%s" height="%s" preserveAspectRatio="xMidYMid slice" clip-path="url(#%s)" />`+"\n",
		html.EscapeString(el.Src), fmtNum(el.X), fmtNum(el.Y), fmtNum(el.W), fmtNum(el.H), clipID)
}

func renderStrokeSVG(buf *bytes.Buffer, el *parsedElem) {
	col := resolveInkHex(el.Color, "#1E293B")
	if el.Stroke != "" {
		col = resolveInkHex(el.Stroke, col)
	}
	d := strings.TrimSpace(el.RawPathD)
	if d == "" {
		d = smoothQuadraticStrokePath(el.Points)
	}
	if d == "" {
		return
	}
	dashAttr := ""
	if el.Dash {
		dashAttr = ` stroke-dasharray="6 5"`
	}
	fmt.Fprintf(buf, `    <path d="%s" fill="none" stroke="%s" stroke-width="%s" stroke-linecap="round" stroke-linejoin="round"%s />`+"\n",
		html.EscapeString(d), col, fmtNum(el.StrokeWidth), dashAttr)
}

func smoothQuadraticStrokePath(pts []pt2) string {
	if len(pts) == 0 {
		return ""
	}
	if len(pts) == 1 {
		p := pts[0]
		return fmt.Sprintf("M %s %s L %s %s", fmtNum(p.X), fmtNum(p.Y), fmtNum(p.X+0.5), fmtNum(p.Y+0.5))
	}
	if len(pts) == 2 {
		return fmt.Sprintf("M %s %s L %s %s", fmtNum(pts[0].X), fmtNum(pts[0].Y), fmtNum(pts[1].X), fmtNum(pts[1].Y))
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "M %s %s", fmtNum(pts[0].X), fmtNum(pts[0].Y))
	for i := 1; i < len(pts)-1; i++ {
		mx := (pts[i].X + pts[i+1].X) * 0.5
		my := (pts[i].Y + pts[i+1].Y) * 0.5
		fmt.Fprintf(&sb, " Q %s %s %s %s", fmtNum(pts[i].X), fmtNum(pts[i].Y), fmtNum(mx), fmtNum(my))
	}
	last := pts[len(pts)-1]
	fmt.Fprintf(&sb, " L %s %s", fmtNum(last.X), fmtNum(last.Y))
	return sb.String()
}

func renderArrowSVG(buf *bytes.Buffer, el *parsedElem, ag struct {
	pathD      string
	pStart     pt2
	pEnd       pt2
	angleStart float64
	angleEnd   float64
	mid        pt2
	minB, maxB pt2
}) {
	if ag.pathD == "" {
		return
	}
	col := resolveInkHex(el.Color, "#1E293B")
	if el.Stroke != "" {
		col = resolveInkHex(el.Stroke, col)
	}
	dashAttr := ""
	if el.Dash {
		dashAttr = ` stroke-dasharray="7 5"`
	}
	fmt.Fprintf(buf, `    <path d="%s" fill="none" stroke="%s" stroke-width="%s" stroke-linecap="round" stroke-linejoin="round"%s />`+"\n",
		ag.pathD, col, fmtNum(el.StrokeWidth), dashAttr)

	headLen := math.Max(9.5, el.StrokeWidth*4.2)
	if el.Head == "end" || el.Head == "both" {
		buf.WriteString(renderArrowHeadPolygon(ag.pEnd, ag.angleEnd, headLen, col))
	}
	if el.Head == "start" || el.Head == "both" {
		buf.WriteString(renderArrowHeadPolygon(ag.pStart, ag.angleStart, headLen, col))
	}

	if lbl := strings.TrimSpace(el.Label); lbl != "" {
		fs := 12.5
		pillW := displayWidthUnits(lbl)*fs*0.58 + 18
		pillH := 23.0
		fmt.Fprintf(buf, `    <rect x="%s" y="%s" width="%s" height="%s" rx="11.5" fill="#FFFFFF" stroke="%s" stroke-opacity="0.35" stroke-width="1.2" />`+"\n",
			fmtNum(ag.mid.X-pillW*0.5), fmtNum(ag.mid.Y-pillH*0.5), fmtNum(pillW), fmtNum(pillH), col)
		fmt.Fprintf(buf, `    <text x="%s" y="%s" text-anchor="middle" dominant-baseline="central" fill="%s" font-size="%s" font-weight="600">%s</text>`+"\n",
			fmtNum(ag.mid.X), fmtNum(ag.mid.Y), col, fmtNum(fs), html.EscapeString(lbl))
	}
}

func renderArrowHeadPolygon(tip pt2, angleRad float64, size float64, color string) string {
	spread := 0.48
	x1 := tip.X - size*math.Cos(angleRad-spread)
	y1 := tip.Y - size*math.Sin(angleRad-spread)
	x2 := tip.X - size*math.Cos(angleRad+spread)
	y2 := tip.Y - size*math.Sin(angleRad+spread)
	xm := tip.X - size*0.72*math.Cos(angleRad)
	ym := tip.Y - size*0.72*math.Sin(angleRad)
	return fmt.Sprintf(`    <polygon points="%s,%s %s,%s %s,%s %s,%s" fill="%s" />`+"\n",
		fmtNum(tip.X), fmtNum(tip.Y), fmtNum(x1), fmtNum(y1), fmtNum(xm), fmtNum(ym), fmtNum(x2), fmtNum(y2), color)
}

func renderCenteredTextLines(buf *bytes.Buffer, cx, cy float64, lines []string, fontSize float64, fill, baseWeight string) {
	if len(lines) == 0 {
		return
	}
	lineH := fontSize * 1.38
	totalH := float64(len(lines)-1) * lineH
	startY := cy - totalH*0.5
	fmt.Fprintf(buf, `    <text x="%s" y="%s" text-anchor="middle" dominant-baseline="central" fill="%s" font-size="%s">`+"\n",
		fmtNum(cx), fmtNum(startY), fill, fmtNum(fontSize))
	for i, ln := range lines {
		w := baseWeight
		if i == 0 && len(lines) > 1 {
			w = "600"
		}
		subSize := fontSize
		if i > 0 && len(lines) > 1 {
			subSize = math.Max(11.5, fontSize-1.5)
		}
		fmt.Fprintf(buf, `      <tspan x="%s" y="%s" font-weight="%s" font-size="%s">%s</tspan>`+"\n",
			fmtNum(cx), fmtNum(startY+float64(i)*lineH), w, fmtNum(subSize), html.EscapeString(ln))
	}
	buf.WriteString("    </text>\n")
}

// wrapTextLines performs CJK + Latin aware word wrapping into display lines.
func wrapTextLines(text string, maxWidthPx, fontSize float64) []string {
	if maxWidthPx < fontSize*2 {
		maxWidthPx = fontSize * 2
	}
	maxUnits := maxWidthPx / (fontSize * 0.56)
	if maxUnits < 4 {
		maxUnits = 4
	}
	paragraphs := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var out []string
	for _, para := range paragraphs {
		if strings.TrimSpace(para) == "" {
			out = append(out, "")
			continue
		}
		var cur strings.Builder
		curUnits := 0.0
		runes := []rune(para)
		for i := 0; i < len(runes); i++ {
			r := runes[i]
			u := runeWidthUnits(r)
			if curUnits+u > maxUnits && cur.Len() > 0 {
				out = append(out, strings.TrimSpace(cur.String()))
				cur.Reset()
				curUnits = 0
				if r == ' ' {
					continue
				}
			}
			cur.WriteRune(r)
			curUnits += u
		}
		if cur.Len() > 0 {
			out = append(out, strings.TrimRight(cur.String(), " "))
		}
	}
	return out
}

func displayWidthUnits(s string) float64 {
	total := 0.0
	for _, r := range s {
		total += runeWidthUnits(r)
	}
	return total
}

func runeWidthUnits(r rune) float64 {
	if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) || (r >= 0xFF00 && r <= 0xFFEF) {
		return 1.85
	}
	if unicode.IsUpper(r) {
		return 1.15
	}
	return 0.95
}

func sanitizeXMLID(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "el"
	}
	return b.String()
}

func fmtNum(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "0"
	}
	if math.Abs(v-math.Round(v)) < 0.005 {
		return strconv.FormatInt(int64(math.Round(v)), 10)
	}
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

func asString(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case json.Number:
		return s.String()
	default:
		return ""
	}
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(n), "px"))
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func firstPresent(obj map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := obj[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func firstNonEmptyString(obj map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strings.TrimSpace(asString(obj[k])); s != "" {
			return s
		}
	}
	return ""
}

func firstFloat(obj map[string]any, fallback float64, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := obj[k]; ok && v != nil {
			if f, fok := asFloat(v); fok && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return f
			}
		}
	}
	return fallback
}

func firstBool(obj map[string]any, keys ...string) bool {
	for _, k := range keys {
		if v, ok := obj[k]; ok && v != nil {
			switch b := v.(type) {
			case bool:
				return b
			case string:
				return strings.EqualFold(strings.TrimSpace(b), "true") || strings.TrimSpace(b) == "1"
			}
		}
	}
	return false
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
.alc-dock{position:fixed;left:50%;bottom:calc(10px + env(safe-area-inset-bottom,0px));transform:translateX(-50%);z-index:60;align-items:center;gap:4px;max-width:calc(100vw - 16px);padding:5px;border-radius:22px;background:var(--m3-low);box-shadow:var(--m3-elev-2)}
.alc-dock .alc-btn{height:34px;border-radius:17px;background:transparent}
.alc-dock .alc-btn:hover:not(:disabled){background:var(--m3-high)}
.alc-dock .alc-btn[aria-pressed="true"]{background:var(--m3-sec-container)}
.alc-pick2{bottom:calc(62px + env(safe-area-inset-bottom,0px));z-index:59}
.alc-pick2 .alc-btn{height:30px;font-size:12px}
.alc-zoom{position:fixed;right:10px;top:58px;z-index:58;flex-direction:column;gap:2px;padding:3px;border-radius:18px;background:var(--m3-low);box-shadow:var(--m3-elev-1)}
.alc-zoom .alc-btn{background:transparent;font-size:16px}
.alc-list{height:52%;max-height:52%}
.alc-list .alc-body{gap:2px;padding-left:10px;padding-right:10px}
.alc-list .alc-find{margin:0 6px 6px;width:auto}
.alc-jump{border-radius:14px}
.alc-jump.on{background:var(--m3-container)}
.alc-jumphead{display:flex;align-items:center;gap:10px;width:100%;min-height:44px;padding:6px 10px;border:0;border-radius:14px;background:transparent;color:var(--m3-ink);font:inherit;font-size:13.5px;text-align:left;cursor:pointer}
.alc-jumphead:hover{background:var(--m3-container)}
.alc-jumphead:focus-visible{outline:2px solid var(--m3-primary);outline-offset:-2px}
.alc-jumphead i{flex:none;width:10px;height:10px;border-radius:3px;background:var(--m3-ink-3);box-shadow:0 0 0 1px var(--m3-outline)}
.alc-jumphead small{flex:none;font-size:11.5px;color:var(--m3-ink-2)}
.alc-edit{display:flex;flex-direction:column;gap:8px;padding:2px 10px 10px}
.alc-add{display:grid;grid-template-columns:repeat(3,1fr);gap:8px}
.alc-add .alc-btn{height:44px;border-radius:14px}
html.al-compact header.topbar .lo-type-label,html.al-compact header.topbar .seed-dot,html.al-compact header.topbar .lo-tb-sep{display:none}
html.al-compact header.topbar{padding:0 8px;gap:4px}
html.al-compact header.topbar .lo-top-btn:has(svg)>span:not(.lo-cnt-badge){display:none}
html[data-velvet-capture] .alc-ui{display:none!important}
html.al-compact header.topbar{flex:none;height:48px}
html.al-compact .workspace{display:block;flex:1 1 0;height:auto}
html.al-compact .canvas-wrap{height:100%;margin:0;border-radius:0}
html.al-compact .tool-palette,html.al-compact .camera-bar,html.al-compact .minimap-card,html.al-compact .inspector.open,html.al-compact #snap-btn{display:none}
html.al-compact.alc-style .inspector.open{display:flex;position:fixed;top:auto;bottom:calc(110px + env(safe-area-inset-bottom,0px));left:8px;right:8px;transform:none;animation:none;max-width:none;justify-content:center;z-index:59}
html.al-compact .toast{top:58px;bottom:auto}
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
/* Phone shell shared by the two infinite canvases. ad adapts one editor's model:
   items(), box(item), camera(), setCamera(c), stage(), select(ids), selected(), canEdit(),
   setText(id, text, firstInSession), add(kind), remove(ids), duplicate(ids), tool(), setTool(t). */
function alcBoard(ad) {
  const { h, btn } = alc;
  const LIMIT = 300;
  let anim = 0;
  let query = '';
  let listKey = '';
  let size = null;
  let hadDesktop = false;
  let deskTool = 'select';
  const root = document.documentElement;
  const stageSize = () => { const s = ad.stage(); return { w: s ? s.clientWidth : 0, h: s ? s.clientHeight : 0 }; };
  const stopAnim = () => { if (anim) cancelAnimationFrame(anim); anim = 0; };
  /* ---- camera ---- */
  function fly(to) {
    stopAnim();
    const from = ad.camera();
    if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) { ad.setCamera(to); return; }
    const start = performance.now();
    const view = stageSize();
    const mid = (c) => ({ x: (view.w / 2 - c.x) / c.z, y: (view.h / 2 - c.y) / c.z });
    const a = mid(from);
    const b = mid(to);
    const frame = (now) => {
      const t = Math.min(1, (now - start) / 280);
      if (t >= 1) { anim = 0; ad.setCamera(to); return; }
      const k = 1 - Math.pow(1 - t, 3);
      const z = from.z * Math.pow(to.z / from.z, k);
      ad.setCamera({ z, x: view.w / 2 - (a.x + (b.x - a.x) * k) * z, y: view.h / 2 - (a.y + (b.y - a.y) * k) * z });
      anim = requestAnimationFrame(frame);
    };
    anim = requestAnimationFrame(frame);
  }
  function frameBox(box, cap) {
    const view = stageSize();
    if (!view.w || !view.h) return null;
    /* Centre in the part of the canvas the list does not cover. */
    const covered = list.isOpen ? list.card.offsetHeight : 64;
    const room = Math.max(120, view.h - covered);
    const pad = 28;
    const z = Math.max(0.1, Math.min(cap, (view.w - pad * 2) / Math.max(1, box.w), (room - pad * 2) / Math.max(1, box.h)));
    return { z, x: view.w / 2 - (box.x + box.w / 2) * z, y: room / 2 - (box.y + box.h / 2) * z };
  }
  function boundsOf(boxes) {
    const x = Math.min(...boxes.map((b) => b.x));
    const y = Math.min(...boxes.map((b) => b.y));
    return { x, y, w: Math.max(...boxes.map((b) => b.x + b.w)) - x, h: Math.max(...boxes.map((b) => b.y + b.h)) - y };
  }
  function fitAll(smooth) {
    const boxes = ad.allBoxes();
    const to = boxes.length ? frameBox(boundsOf(boxes), 1.25) : { x: 40, y: 40, z: 1 };
    if (!to) return;
    if (smooth) fly(to); else { stopAnim(); ad.setCamera(to); }
  }
  function zoomStep(k) {
    const view = stageSize();
    const c = ad.camera();
    const z = Math.max(0.15, Math.min(3, c.z * k));
    fly({ z, x: view.w / 2 - (view.w / 2 - c.x) * z / c.z, y: view.h / 2 - (view.h / 2 - c.y) * z / c.z });
  }
  /* ---- docks ---- */
  const panBtn = btn('浏览', () => { ad.setTool(ad.tool() === ad.panTool ? 'select' : ad.panTool); refresh(); });
  const addBtn = btn('+ 便签/节点', () => openAdd());
  const listBtn = btn('节点列表', () => openList());
  const dock = h('div', { class: 'alc-ui alc-dock', role: 'toolbar', 'aria-label': '画布操作' }, panBtn, addBtn, listBtn, btn('适应屏幕', () => fitAll(true)));
  const styleBtn = btn('样式', () => { root.classList.toggle('alc-style'); refresh(); });
  const pickBar = h('div', { class: 'alc-ui alc-dock alc-pick2', role: 'toolbar', 'aria-label': '选中节点', hidden: true },
    btn('编辑文字', () => { const it = current(); if (it) openList(it.key, true); }), styleBtn,
    btn('复制', () => ad.duplicate(ad.selected())), alc.confirmBtn('删除', '确认删除', () => ad.remove(ad.selected())));
  document.body.append(dock, pickBar, h('div', { class: 'alc-ui alc-zoom' },
    btn('+', () => zoomStep(1.3), 'ico', { 'aria-label': '放大' }), btn('−', () => zoomStep(1 / 1.3), 'ico', { 'aria-label': '缩小' })));
  /* ---- add ---- */
  const addSheet = alc.sheet('添加到画布');
  function openAdd() {
    addSheet.body.replaceChildren(h('div', { class: 'alc-add' }, ...ad.kinds.map(([kind, label]) => btn(label, () => {
      addSheet.close();
      const view = stageSize();
      const c = ad.camera();
      const id = ad.add(kind, { x: (view.w / 2 - c.x) / c.z, y: ((view.h - 64) / 2 - c.y) / c.z });
      if (id) requestAnimationFrame(() => openList(id, true));
    }))));
    addSheet.open();
  }
  /* ---- jump list ---- */
  const list = alc.sheet('节点跳转列表', { cls: 'alc-list', modeless: true, onClose: () => { flush(); reveal = null; query = ''; find.value = ''; refresh(); } });
  const find = h('input', { class: 'alc-in alc-find', type: 'search', placeholder: '搜索节点文字', 'aria-label': '搜索节点文字' });
  find.addEventListener('input', () => { query = find.value.trim().toLowerCase(); drawList(); });
  const rowsBox = h('div', {});
  list.body.append(find, rowsBox);
  const current = () => { const ids = new Set(ad.selected()); return ids.size ? ad.items().find((it) => it.ids.some((id) => ids.has(id))) : null; };
  const textOf = (it) => (it.label || '').replace(/\s+/g, ' ').trim();
  /* ---- quick edit: live on the canvas, one undo step per visit to a field ---- */
  let edit = null;
  function flush() {
    if (!edit) return;
    clearTimeout(edit.timer);
    const e = edit;
    if (e.area.value === e.last) return;
    if (!e.area.value.trim() && e.field.required) return;
    e.last = e.area.value;
    ad.setText(e.field.id, e.area.value, e.first);
    e.first = false;
  }
  function fieldArea(field) {
    const area = h('textarea', { class: 'alc-in', rows: 1, readOnly: !ad.canEdit(), placeholder: '输入文字', 'aria-label': '节点文字' });
    area.dataset.alcField = field.id;
    area.value = field.value;
    area.addEventListener('focus', () => { edit = { area, field, first: true, last: area.value, timer: 0 }; });
    area.addEventListener('input', () => {
      alc.grow(area);
      if (!edit || edit.area !== area) return;
      clearTimeout(edit.timer);
      edit.timer = setTimeout(flush, 260);
    });
    area.addEventListener('blur', () => { flush(); edit = null; refresh(); });
    return area;
  }
  function jump(it) {
    flush();
    ad.select(it.ids);
    const to = frameBox(ad.box(it), 1.4);
    if (to) fly(to);
    reveal = reveal || { key: it.key, typing: false };
    refresh();
  }
  /* The new selection may land a render later, so remember which row to show or type in. */
  let reveal = null;
  function drawList() {
    const all = ad.items();
    const ids = new Set(ad.selected());
    const hits = query ? all.filter((it) => (textOf(it) + ' ' + it.kind).toLowerCase().includes(query)) : all;
    const now = current();
    const shown = hits.slice(0, LIMIT);
    if (now && !shown.some((it) => it.key === now.key)) shown.unshift(now);
    find.style.display = all.length > 8 ? '' : 'none';
    list.heading.textContent = '节点跳转列表 (' + all.length + ')';
    const key = JSON.stringify([ad.canEdit(), query, now && now.key, now && now.fields.map((f) => f.id), hits.length, shown.map((it) => it.key)]);
    if (key !== listKey) {
      listKey = key;
      const held = document.activeElement && document.activeElement.dataset ? document.activeElement.dataset.alcField : '';
      const caret = held ? [document.activeElement.selectionStart, document.activeElement.selectionEnd, document.activeElement.value] : null;
      const at = list.body.scrollTop;
      rowsBox.replaceChildren(...shown.map((it) => {
        const on = !!now && it.key === now.key;
        const row = h('div', { class: 'alc-jump' + (on ? ' on' : '') }, h('button', { class: 'alc-jumphead', 'aria-current': String(on), onclick: () => jump(it) },
          h('i', { style: 'background:' + (it.color || '') }), h('span', { class: 'alc-grow alc-trunc' }), h('small', {}, it.kind)));
        row.dataset.key = it.key;
        if (on) row.append(h('div', { class: 'alc-edit' }, ...it.fields.map(fieldArea),
          ad.canEdit() ? h('div', { class: 'alc-row' }, btn('复制', () => ad.duplicate(it.ids)), alc.confirmBtn('删除', '确认删除', () => { edit = null; ad.remove(it.ids); })) : null));
        return row;
      }), ...(hits.length > shown.length ? [h('div', { class: 'alc-hint' }, '还有 ' + (hits.length - shown.length) + ' 个节点，搜索可缩小范围。')] : []),
      ...(shown.length ? [] : [h('div', { class: 'alc-hint' }, query ? '没有匹配的节点。' : '画布还是空的，先加一张便签或一个节点。')]));
      list.body.scrollTop = at;
      if (held) {
        const again = rowsBox.querySelector('[data-alc-field="' + CSS.escape(held) + '"]');
        if (again) { again.value = caret[2]; again.focus({ preventScroll: true }); again.setSelectionRange(caret[0], caret[1]); alc.grow(again); }
      }
    }
    shown.forEach((it) => {
      const row = rowsBox.querySelector('[data-key="' + CSS.escape(it.key) + '"]');
      if (!row) return;
      const name = row.querySelector('.alc-trunc');
      const text = textOf(it) || '未命名' + it.kind;
      if (name.textContent !== text) name.textContent = text;
      it.fields.forEach((f) => {
        const area = row.querySelector('[data-alc-field="' + CSS.escape(f.id) + '"]');
        if (!area) return;
        if (area !== document.activeElement && area.value !== f.value) area.value = f.value;
        if (!area.style.height || area !== document.activeElement) alc.grow(area);
      });
    });
    if (!reveal || !now || now.key !== reveal.key) return;
    const row = rowsBox.querySelector('.alc-jump.on');
    const area = reveal.typing && ad.canEdit() && row.querySelector('textarea');
    reveal = null;
    row.scrollIntoView({ block: 'nearest' });
    if (area) { area.focus({ preventScroll: true }); area.select(); }
  }
  function openList(key, typing) {
    root.classList.remove('alc-style');
    listKey = '';
    list.open();
    const it = key && ad.items().find((x) => x.key === key || x.ids.includes(key));
    reveal = it ? { key: it.key, typing: !!typing } : null;
    if (it) jump(it); else refresh();
  }
  /* ---- sync with the editor ---- */
  let queued = false;
  function refresh() {
    if (!alc.on || queued) return;
    queued = true;
    queueMicrotask(() => {
      queued = false;
      if (!alc.on) return;
      const picked = ad.selected().length > 0;
      if (!picked) root.classList.remove('alc-style');
      panBtn.setAttribute('aria-pressed', String(ad.tool() === ad.panTool));
      addBtn.disabled = !ad.canEdit();
      listBtn.textContent = '节点列表 (' + ad.items().length + ')';
      styleBtn.setAttribute('aria-pressed', String(root.classList.contains('alc-style')));
      dock.hidden = list.isOpen;
      pickBar.hidden = !picked || !ad.canEdit() || list.isOpen;
      if (list.isOpen) drawList();
    });
  }
  /* Browsing with one finger should still allow picking a node: a press that never moved is a tap. */
  let press = null;
  function watch(stage) {
    stage.addEventListener('pointerdown', (e) => {
      stopAnim();
      press = alc.on && e.button === 0 && ad.tool() === ad.panTool && !e.target.closest('button,input,textarea,select,header,aside') ? { x: e.clientX, y: e.clientY } : null;
    }, true);
    stage.addEventListener('pointerup', (e) => {
      const from = press;
      press = null;
      if (!from || Math.hypot(e.clientX - from.x, e.clientY - from.y) > 6) return;
      const box = stage.getBoundingClientRect();
      const c = ad.camera();
      const x = (e.clientX - box.left - c.x) / c.z;
      const y = (e.clientY - box.top - c.y) / c.z;
      const under = ad.items().map((it) => ({ it, b: ad.box(it) })).filter(({ it, b }) => !it.line && x >= b.x && x <= b.x + b.w && y >= b.y && y <= b.y + b.h);
      under.sort((p, q) => p.b.w * p.b.h - q.b.w * q.b.h);
      ad.select(under.length ? under[0].it.ids : []);
      refresh();
    }, true);
    stage.addEventListener('wheel', stopAnim, { capture: true, passive: true });
    new ResizeObserver(() => { size = stageSize(); }).observe(stage);
    size = stageSize();
  }
  /* Crossing 768px keeps the same spot of the canvas in the middle of the new, differently sized view. */
  alc.onChange((compact) => {
    stopAnim();
    const old = size;
    const c = ad.ready() && ad.camera();
    if (compact) { deskTool = ad.tool() || 'select'; if (ad.ready()) ad.setTool(ad.panTool); }
    else { root.classList.remove('alc-style'); if (ad.ready()) ad.setTool(deskTool); }
    const view = stageSize();
    if (!compact && !hadDesktop) { if (ad.ready()) ad.desktopFit(); }
    else if (c && old && old.w && view.w) ad.setCamera({ z: c.z, x: c.x + (view.w - old.w) / 2, y: c.y + (view.h - old.h) / 2 });
    if (!compact) hadDesktop = true;
    size = view;
    refresh();
  });
  return { refresh, fitAll, watch, markDesktop: () => { hadDesktop = true; } };
}
(() => {
  const KIND = { note: '便签', container: '分组', text: '文本', arrow: '连线', image: '图片', shape: '节点' };
  const COLORS = { blue: '#5B8DEF', green: '#38B26F', yellow: '#F2C138', peach: '#F29157', pink: '#E66CA3', purple: '#9470E8', white: '#C9CED8' };
  const NEW = {
    note: { type: 'note', w: 210, h: 156, text: '', color: 'yellow', tilt: 0 },
    rect: { type: 'shape', kind: 'rect', w: 210, h: 88, text: '新模块节点', color: 'blue' },
    rounded: { type: 'shape', kind: 'rounded', w: 210, h: 88, text: '新模块节点', color: 'blue' },
    diamond: { type: 'shape', kind: 'diamond', w: 180, h: 110, text: '条件判断', color: 'peach' },
    ellipse: { type: 'shape', kind: 'ellipse', w: 210, h: 88, text: '新模块节点', color: 'green' },
    text: { type: 'text', w: 120, h: 32, text: '标题或说明', fontSize: 18, color: 'ink' },
    container: { type: 'container', w: 460, h: 280, text: '核心服务分组', color: 'white' }
  };
  const words = (el) => (elCategory(el) === 'arrow' ? el.label : el.text) || '';
  const persist = (prev) => { renderScene(); void diffAndPersistFromSnapshot(prev); };
  const board = alcBoard({
    panTool: 'pan',
    kinds: [['note', '便签'], ['rect', '矩形'], ['rounded', '圆角框'], ['diamond', '判断'], ['ellipse', '椭圆'], ['text', '文本'], ['container', '分组容器'], ['image', '图片']],
    ready: () => true,
    stage: () => $('canvas-wrap'),
    tool: () => state.tool,
    setTool: (t) => setTool(t),
    canEdit: canEditBoard,
    camera: () => ({ x: state.camera.panX, y: state.camera.panY, z: state.camera.zoom }),
    setCamera: (c) => {
      const zoomed = c.z !== state.camera.zoom;
      state.camera = { panX: c.x, panY: c.y, zoom: c.z };
      updateCameraTransform();
      /* Handles are drawn at 1/zoom, so they need a redraw to keep their size on screen. */
      if (zoomed) renderSelectionOverlay();
    },
    desktopFit: () => baseFit(),
    allBoxes: () => Object.keys(state.elements).map((id) => getElementBox(id)),
    items: () => orderedElementIds().map((id) => ({ id, el: state.elements[id], cat: elCategory(state.elements[id]) }))
      .filter(({ el, cat }) => cat !== 'stroke' && (cat !== 'arrow' || words(el).trim()))
      .map(({ id, el, cat }) => ({ key: id, ids: [id], kind: KIND[cat], label: words(el), line: cat === 'arrow',
        color: COLORS[el.color] || (/^#/.test(el.color || '') ? el.color : ''),
        fields: cat === 'image' ? [] : [{ id, value: words(el), required: cat === 'text' }] })),
    box: (it) => getElementBox(it.key),
    selected: () => [...state.selectedIds].filter((id) => state.elements[id]),
    select: (ids) => { if (state.editingId) commitInlineEdit(); state.selectedIds = new Set(ids); renderScene(); syncInspectorUI(); },
    setText: (id, value, first) => {
      const el = state.elements[id];
      if (!el || !canEditBoard()) return;
      const prev = cloneSnapshot();
      if (elCategory(el) === 'arrow') el.label = value.trim(); else el.text = value;
      if (first) pushUndoSnapshot(prev);
      persist(prev);
    },
    add: (kind, at) => {
      if (!requireEditableOrToast()) return '';
      if (kind === 'image') { setTool('image'); return ''; }
      const prev = cloneSnapshot();
      const seed = NEW[kind];
      const shift = Object.keys(state.elements).length % 5 * 18;
      const id = newElementId(kind === 'note' ? 'note' : kind === 'container' ? 'grp' : kind === 'text' ? 'txt' : 'n');
      state.elements[id] = normalizeElem({ ...seed, x: Math.round(at.x - seed.w / 2 + shift), y: Math.round(at.y - seed.h / 2 + shift) });
      if (kind === 'container') state.meta.order.unshift(id); else state.meta.order.push(id);
      pushUndoSnapshot(prev);
      state.selectedIds = new Set([id]);
      persist(prev);
      return id;
    },
    duplicate: (ids) => { state.selectedIds = new Set(ids); duplicateSelection(); syncInspectorUI(); },
    remove: (ids) => { state.selectedIds = new Set(ids); deleteSelection(); syncInspectorUI(); }
  });
  const baseFit = fitCanvasToContent;
  fitCanvasToContent = function () { if (alc.on) board.fitAll(false); else { baseFit(); board.markDesktop(); } };
  const baseFocus = focusElementSmooth;
  focusElementSmooth = function (id) { baseFocus(id); board.refresh(); };
  const baseScene = renderScene;
  renderScene = function () { baseScene(); board.refresh(); };
  const baseInspector = syncInspectorUI;
  syncInspectorUI = function () { baseInspector(); board.refresh(); };
  const baseTool = setTool;
  setTool = function (t) { baseTool(t); board.refresh(); };
  board.watch($('canvas-wrap'));
  alc.parkRail($('right-rail'), () => toggleRightRail(false), () => !state.railCollapsed, () => { const pref = railPref.get(); toggleRightRail(true); railPref.set(pref); });
  alc.apply();
})();
`
