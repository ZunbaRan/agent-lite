package canvascore

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// MarkerRelPath is the canonical manifest file identifying a Velvet Canvas Studio folder
// (distinct from wbcore's "db/board/meta.json" so both Whiteboard and Velvet Canvas coexist cleanly).
const MarkerRelPath = "db/canvas/meta.json"

//go:embed canvas_ui/index.html
var embeddedEditorHTML string

// EditorHTML returns the self-contained zero-CDN 4-skin Velvet Canvas web editor HTML.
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

// IsCanvasFolder reports whether absRoot contains db/canvas/meta.json.
func IsCanvasFolder(absRoot string) bool {
	if strings.TrimSpace(absRoot) == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(absRoot, filepath.FromSlash(MarkerRelPath)))
	return err == nil && !st.IsDir()
}

// ReadTitle reads the human-readable title from <absRoot>/db/canvas/meta.json.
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
		return "Velvet 自由画布"
	}
	return base
}

func writeAtomic(dst string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cv-tmp-*")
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

// Scaffold initializes a new Velvet Canvas Studio folder at absRoot with db/canvas/meta.json
// and a clean starter Frame + connected architecture nodes + collaboration tip note.
func Scaffold(absRoot, title string) error {
	absRoot = strings.TrimSpace(absRoot)
	if absRoot == "" {
		return errors.New("canvascore: absRoot is empty")
	}
	cleanRoot, err := filepath.Abs(absRoot)
	if err != nil {
		return err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "Velvet 自由画布"
	}

	order := []string{"f_main", "n_input", "n_core", "n_output", "note_tip", "a_1", "a_2"}
	meta := map[string]any{
		"v":        1,
		"title":    title,
		"order":    order,
		"showGrid": true,
	}

	starterElements := map[string]map[string]any{
		"f_main": {
			"id":       "f_main",
			"type":     "frame",
			"x":        70,
			"y":        100,
			"w":        1060,
			"h":        430,
			"rotation": 0,
			"color":    "black",
			"size":     "m",
			"opacity":  1,
			"label":    title,
		},
		"n_input": {
			"id":       "n_input",
			"type":     "geo",
			"geo":      "rectangle",
			"x":        115,
			"y":        194,
			"w":        215,
			"h":        96,
			"rotation": 0,
			"color":    "blue",
			"fill":     "semi",
			"dash":     "draw",
			"size":     "m",
			"font":     "sans",
			"opacity":  1,
			"label":    "需求输入与上下文\n用户目标 · 约束边界",
		},
		"n_core": {
			"id":       "n_core",
			"type":     "geo",
			"geo":      "diamond",
			"x":        455,
			"y":        172,
			"w":        284,
			"h":        140,
			"rotation": 0,
			"color":    "violet",
			"fill":     "semi",
			"dash":     "draw",
			"size":     "m",
			"font":     "sans",
			"opacity":  1,
			"label":    "架构编排与拆解\n@Agent 协同",
		},
		"n_output": {
			"id":       "n_output",
			"type":     "geo",
			"geo":      "ellipse",
			"x":        865,
			"y":        194,
			"w":        220,
			"h":        96,
			"rotation": 0,
			"color":    "green",
			"fill":     "semi",
			"dash":     "draw",
			"size":     "m",
			"font":     "sans",
			"opacity":  1,
			"label":    "交付物与验收\n2x PNG / SVG 导出",
		},
		"note_tip": {
			"id":       "note_tip",
			"type":     "note",
			"x":        492,
			"y":        350,
			"w":        210,
			"h":        142,
			"rotation": 0,
			"color":    "yellow",
			"size":     "s",
			"font":     "sans",
			"opacity":  1,
			"text":     "提示：按 C 打点评论并 @Agent，或按 K 开启激光笔演示 ✨",
		},
		"a_1": {
			"id":             "a_1",
			"type":           "arrow",
			"x":              0,
			"y":              0,
			"start":          map[string]any{"x": 330, "y": 242},
			"end":            map[string]any{"x": 455, "y": 242},
			"bend":           -32,
			"routing":        "curved",
			"color":          "blue",
			"dash":           "draw",
			"size":           "m",
			"font":           "sans",
			"opacity":        1,
			"label":          "上下文注入",
			"labelBg":        "#ffffff",
			"startBinding":   map[string]any{"shapeId": "n_input", "anchor": []float64{0.5, 0.5}},
			"endBinding":     map[string]any{"shapeId": "n_core", "anchor": []float64{0.5, 0.5}},
			"arrowheadStart": "none",
			"arrowheadEnd":   "arrow",
		},
		"a_2": {
			"id":             "a_2",
			"type":           "arrow",
			"x":              0,
			"y":              0,
			"start":          map[string]any{"x": 739, "y": 242},
			"end":            map[string]any{"x": 865, "y": 242},
			"bend":           0,
			"routing":        "elbow",
			"color":          "violet",
			"dash":           "solid",
			"size":           "m",
			"font":           "sans",
			"opacity":        1,
			"label":          "A* 绕障",
			"labelBg":        "#ffffff",
			"startBinding":   map[string]any{"shapeId": "n_core", "anchor": []float64{0.5, 0.5}},
			"endBinding":     map[string]any{"shapeId": "n_output", "anchor": []float64{0.5, 0.5}},
			"arrowheadStart": "none",
			"arrowheadEnd":   "triangle",
		},
	}

	if err := writeJSONDoc(filepath.Join(cleanRoot, "db", "canvas", "meta.json"), meta); err != nil {
		return err
	}
	for id, el := range starterElements {
		if err := writeJSONDoc(filepath.Join(cleanRoot, "db", "elements", id+".json"), el); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Join(cleanRoot, "_blobs"), 0o755); err != nil {
		return err
	}
	return nil
}

func normalizeDocKey(k string) (docKey string, fileLabel string) {
	k = strings.TrimSpace(strings.ReplaceAll(k, "\\", "/"))
	k = strings.TrimPrefix(k, "./")
	k = strings.TrimPrefix(k, "/")
	k = strings.TrimPrefix(k, "db/")
	k = strings.TrimSuffix(k, ".json")
	if k == "" || strings.Contains(k, "..") {
		return "", "db/" + k + ".json"
	}
	return k, "db/" + k + ".json"
}

var validCanvasShapeTypes = map[string]bool{
	"geo":       true,
	"rectangle": true,
	"rect":      true,
	"ellipse":   true,
	"diamond":   true,
	"triangle":  true,
	"hexagon":   true,
	"cylinder":  true,
	"pill":      true,
	"shape":     true,
	"arrow":     true,
	"line":      true,
	"note":      true,
	"sticky":    true,
	"text":      true,
	"frame":     true,
	"container": true,
	"image":     true,
	"draw":      true,
	"highlight": true,
	"stroke":    true,
}

// Check validates a Velvet Canvas document map (`canvas/meta` and `elements/<id>`).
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
				Message: "无效的画布文档路径。",
			})
			continue
		}
		normDocs[dk] = struct {
			file string
			raw  string
		}{file: fl, raw: docs[origKey]}
	}

	metaEntry, hasMeta := normDocs["canvas/meta"]
	if !hasMeta {
		findings = append(findings, Finding{
			File:    "db/canvas/meta.json",
			Level:   "error",
			Message: "缺少画布元数据文件 db/canvas/meta.json。",
		})
	} else {
		var metaObj map[string]any
		if err := json.Unmarshal([]byte(metaEntry.raw), &metaObj); err != nil || metaObj == nil {
			findings = append(findings, Finding{
				File:    metaEntry.file,
				Level:   "error",
				Message: fmt.Sprintf("canvas/meta 不是合法的 JSON 对象: %v", err),
			})
		}
	}

	elementIDs := map[string]bool{}
	parsedElems := map[string]map[string]any{}

	for dk, entry := range normDocs {
		if !strings.HasPrefix(dk, "elements/") {
			continue
		}
		id := strings.TrimPrefix(dk, "elements/")
		var obj map[string]any
		if err := json.Unmarshal([]byte(entry.raw), &obj); err != nil || obj == nil {
			findings = append(findings, Finding{
				File:    entry.file,
				Level:   "error",
				Message: fmt.Sprintf("图元 %s 不是合法的 JSON 对象: %v", id, err),
			})
			continue
		}
		typ, _ := obj["type"].(string)
		typ = strings.ToLower(strings.TrimSpace(typ))
		if !validCanvasShapeTypes[typ] {
			findings = append(findings, Finding{
				File:    entry.file,
				Level:   "error",
				Message: fmt.Sprintf("图元 %s 包含未识别的 type=%q。", id, typ),
			})
			continue
		}
		elementIDs[id] = true
		parsedElems[id] = obj
	}

	for id, obj := range parsedElems {
		typ, _ := obj["type"].(string)
		typ = strings.ToLower(strings.TrimSpace(typ))
		fl := "db/elements/" + id + ".json"
		if typ == "arrow" || typ == "line" {
			checkBinding := func(field string) {
				if b, ok := obj[field].(map[string]any); ok && b != nil {
					if targetID, tok := b["shapeId"].(string); tok && strings.TrimSpace(targetID) != "" {
						if !elementIDs[strings.TrimSpace(targetID)] {
							findings = append(findings, Finding{
								File:    fl,
								Level:   "warning",
								Message: fmt.Sprintf("箭头 %s 的 %s 引用了不存在的图元 %q。", id, field, targetID),
							})
						}
					}
				}
			}
			checkBinding("startBinding")
			checkBinding("endBinding")
		}
	}

	return findings
}

func numVal(m map[string]any, key string, def float64) float64 {
	if v, ok := m[key]; ok {
		switch n := v.(type) {
		case float64:
			if !math.IsNaN(n) && !math.IsInf(n, 0) {
				return n
			}
		case int:
			return float64(n)
		}
	}
	return def
}

func strVal(m map[string]any, key string) string {
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

var lightStrokePalette = map[string]string{
	"black":        "#1d1d1f",
	"grey":         "#6e7682",
	"light-violet": "#a855f7",
	"violet":       "#6d28d9",
	"blue":         "#2563eb",
	"light-blue":   "#0284c7",
	"yellow":       "#ca8a04",
	"orange":       "#ea580c",
	"green":        "#15803d",
	"light-green":  "#22c55e",
	"light-red":    "#e11d48",
	"red":          "#dc2626",
}

var lightFillPalette = map[string]string{
	"black":        "#e8eaee",
	"grey":         "#e6e8ec",
	"light-violet": "#f3e8ff",
	"violet":       "#ede9fe",
	"blue":         "#dbeafe",
	"light-blue":   "#e0f2fe",
	"yellow":       "#fef9c3",
	"orange":       "#ffedd5",
	"green":        "#dcfce7",
	"light-green":  "#ecfccb",
	"light-red":    "#ffe4e6",
	"red":          "#fee2e2",
}

func strokeHex(col string) string {
	if strings.HasPrefix(col, "#") {
		return col
	}
	if h, ok := lightStrokePalette[strings.ToLower(col)]; ok {
		return h
	}
	return "#1d1d1f"
}

func fillHex(col, fillMode string) string {
	if fillMode == "none" {
		return "none"
	}
	if strings.HasPrefix(col, "#") {
		return col
	}
	if h, ok := lightFillPalette[strings.ToLower(col)]; ok {
		return h
	}
	return "#f5f9ff"
}

// ExportSVG renders a Velvet Canvas document map into a clean, self-contained vector SVG file.
func ExportSVG(docs map[string]string) ([]byte, error) {
	var order []string
	if rawMeta, ok := docs["canvas/meta"]; ok {
		var meta struct {
			Order []string `json:"order"`
		}
		_ = json.Unmarshal([]byte(rawMeta), &meta)
		order = meta.Order
	}

	elems := map[string]map[string]any{}
	for k, raw := range docs {
		dk, _ := normalizeDocKey(k)
		if !strings.HasPrefix(dk, "elements/") {
			continue
		}
		id := strings.TrimPrefix(dk, "elements/")
		var obj map[string]any
		if json.Unmarshal([]byte(raw), &obj) == nil && obj != nil {
			elems[id] = obj
		}
	}

	seen := map[string]bool{}
	orderedIDs := make([]string, 0, len(elems))
	for _, id := range order {
		if elems[id] != nil && !seen[id] {
			seen[id] = true
			orderedIDs = append(orderedIDs, id)
		}
	}
	extra := make([]string, 0, len(elems))
	for id := range elems {
		if !seen[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(extra)
	orderedIDs = append(orderedIDs, extra...)

	// Partition frames -> highlights -> foreground
	var frames, highlights, foreground []string
	for _, id := range orderedIDs {
		el := elems[id]
		typ := strings.ToLower(strVal(el, "type"))
		isHL, _ := el["isHighlight"].(bool)
		if typ == "frame" || typ == "container" {
			frames = append(frames, id)
		} else if typ == "highlight" || (typ == "draw" && isHL) {
			highlights = append(highlights, id)
		} else {
			foreground = append(foreground, id)
		}
	}
	finalOrder := append(append(frames, highlights...), foreground...)

	minX, minY := 1e9, 1e9
	maxX, maxY := -1e9, -1e9
	expandBounds := func(x, y, w, h float64) {
		if x < minX {
			minX = x
		}
		if y < minY {
			minY = y
		}
		if x+w > maxX {
			maxX = x + w
		}
		if y+h > maxY {
			maxY = y + h
		}
	}

	boxOf := func(id string) (float64, float64, float64, float64, bool) {
		el := elems[id]
		if el == nil {
			return 0, 0, 0, 0, false
		}
		x := numVal(el, "x", 0)
		y := numVal(el, "y", 0)
		w := numVal(el, "w", 160)
		h := numVal(el, "h", 80)
		return x, y, w, h, true
	}

	for _, id := range finalOrder {
		el := elems[id]
		typ := strings.ToLower(strVal(el, "type"))
		if typ == "arrow" || typ == "line" {
			sx, sy, ex, ey := resolveArrowEndpoints(el, boxOf)
			expandBounds(math.Min(sx, ex)-20, math.Min(sy, ey)-20, math.Abs(ex-sx)+40, math.Abs(ey-sy)+40)
			continue
		}
		x := numVal(el, "x", 0)
		y := numVal(el, "y", 0)
		w := numVal(el, "w", 200)
		h := numVal(el, "h", 100)
		if typ == "frame" {
			expandBounds(x, y-28, w, h+28)
		} else {
			expandBounds(x, y, w, h)
		}
	}
	if minX > maxX {
		minX, minY, maxX, maxY = 0, 0, 800, 520
	}

	pad := 36.0
	vx := minX - pad
	vy := minY - pad
	vw := math.Max(200, (maxX-minX)+pad*2)
	vh := math.Max(160, (maxY-minY)+pad*2)

	var buf bytes.Buffer
	fmt.Fprintf(&buf, `<?xml version="1.0" encoding="UTF-8"?>`+"\n")
	fmt.Fprintf(&buf, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="%.1f %.1f %.1f %.1f">`+"\n",
		int(math.Round(vw)), int(math.Round(vh)), vx, vy, vw, vh)
	fmt.Fprintf(&buf, `  <rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" fill="#f8f9fb" />`+"\n", vx, vy, vw, vh)

	for _, id := range finalOrder {
		el := elems[id]
		typ := strings.ToLower(strVal(el, "type"))
		col := strVal(el, "color")
		if col == "" {
			col = "black"
		}
		stroke := strokeHex(col)
		if cs := strVal(el, "customStroke"); cs != "" {
			stroke = cs
		}
		x := numVal(el, "x", 0)
		y := numVal(el, "y", 0)
		w := numVal(el, "w", 200)
		h := numVal(el, "h", 96)

		switch typ {
		case "frame", "container":
			lbl := strVal(el, "label")
			if lbl == "" {
				lbl = strVal(el, "text")
			}
			bg := "#ffffff"
			if cf := strVal(el, "customFill"); cf != "" {
				bg = cf
			}
			if lbl != "" {
				fmt.Fprintf(&buf, `  <text x="%.1f" y="%.1f" font-size="13" font-weight="600" font-family="sans-serif" fill="#475569">%s</text>`+"\n",
					x+2, y-8, html.EscapeString(lbl))
			}
			fmt.Fprintf(&buf, `  <rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="8" fill="%s" stroke="rgba(15,23,42,0.18)" stroke-width="1.5" />`+"\n",
				x, y, w, h, html.EscapeString(bg))

		case "note", "sticky":
			txt := strVal(el, "text")
			fmt.Fprintf(&buf, `  <rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="9" fill="#fef08a" stroke="rgba(180,145,20,0.28)" stroke-width="1.2" />`+"\n",
				x, y, w, h)
			writeCenteredMultilineText(&buf, txt, x+w*0.5, y+h*0.5, 16, "#1f2329", 400)

		case "text":
			txt := strVal(el, "text")
			tc := stroke
			if cc := strVal(el, "customColor"); cc != "" {
				tc = cc
			}
			fs := numVal(el, "fontSizeOverride", 18)
			fw := int(numVal(el, "fontWeight", 400))
			align := strVal(el, "align")
			anchor := "start"
			tx := x
			if align == "center" {
				anchor = "middle"
				tx = x + w*0.5
			} else if align == "right" {
				anchor = "end"
				tx = x + w
			}
			writeAlignedMultilineText(&buf, txt, tx, y+fs, fs, tc, fw, anchor)

		case "image":
			src := strVal(el, "src")
			if src != "" {
				fmt.Fprintf(&buf, `  <image href="%s" x="%.1f" y="%.1f" width="%.1f" height="%.1f" />`+"\n",
					html.EscapeString(src), x, y, w, h)
			}

		case "draw", "highlight", "stroke":
			pts, _ := el["points"].([]any)
			if len(pts) >= 2 {
				var d strings.Builder
				for i, rawPt := range pts {
					arr, ok := rawPt.([]any)
					if !ok || len(arr) < 2 {
						continue
					}
					px, _ := arr[0].(float64)
					py, _ := arr[1].(float64)
					if i == 0 {
						fmt.Fprintf(&d, "M %.1f %.1f", x+px, y+py)
					} else {
						fmt.Fprintf(&d, " L %.1f %.1f", x+px, y+py)
					}
				}
				isHL, _ := el["isHighlight"].(bool)
				sw := 3.5
				op := 1.0
				if typ == "highlight" || isHL {
					sw = 22.0
					op = 0.36
				}
				fmt.Fprintf(&buf, `  <path d="%s" fill="none" stroke="%s" stroke-width="%.1f" stroke-linecap="round" stroke-linejoin="round" opacity="%.2f" />`+"\n",
					d.String(), stroke, sw, op)
			}

		case "arrow", "line":
			sx, sy, ex, ey := resolveArrowEndpoints(el, boxOf)
			if cc := strVal(el, "customColor"); cc != "" {
				stroke = cc
			}
			bend := numVal(el, "bend", 0)
			routing := strVal(el, "routing")
			var pathD string
			midX, midY := (sx+ex)*0.5, (sy+ey)*0.5
			if routing == "elbow" {
				pathD = fmt.Sprintf("M %.1f %.1f L %.1f %.1f L %.1f %.1f L %.1f %.1f", sx, sy, midX, sy, midX, ey, ex, ey)
				midY = (sy + ey) * 0.5
			} else if routing != "straight" && math.Abs(bend) >= 2 {
				dx, dy := ex-sx, ey-sy
				l := math.Hypot(dx, dy)
				if l < 1 {
					l = 1
				}
				nx, ny := -dy/l, dx/l
				cx := midX + nx*bend*1.6
				cy := midY + ny*bend*1.6
				midX = midX + nx*bend*0.8
				midY = midY + ny*bend*0.8
				pathD = fmt.Sprintf("M %.1f %.1f Q %.1f %.1f %.1f %.1f", sx, sy, cx, cy, ex, ey)
			} else {
				pathD = fmt.Sprintf("M %.1f %.1f L %.1f %.1f", sx, sy, ex, ey)
			}
			fmt.Fprintf(&buf, `  <path d="%s" fill="none" stroke="%s" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" />`+"\n",
				pathD, stroke)
			// Arrowhead at end
			angle := math.Atan2(ey-sy, ex-sx)
			a1 := angle + math.Pi - 0.45
			a2 := angle + math.Pi + 0.45
			hl := 10.5
			fmt.Fprintf(&buf, `  <path d="M %.1f %.1f L %.1f %.1f L %.1f %.1f" fill="none" stroke="%s" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" />`+"\n",
				ex+math.Cos(a1)*hl, ey+math.Sin(a1)*hl, ex, ey, ex+math.Cos(a2)*hl, ey+math.Sin(a2)*hl, stroke)
			if lbl := strings.TrimSpace(strVal(el, "label")); lbl != "" {
				writeCenteredMultilineText(&buf, lbl, midX, midY-8, 13, stroke, 500)
			}

		default: // geo
			geo := strings.ToLower(strVal(el, "geo"))
			if geo == "" {
				geo = typ
			}
			fillMode := strVal(el, "fill")
			if fillMode == "" {
				fillMode = "semi"
			}
			fill := fillHex(col, fillMode)
			if cf := strVal(el, "customFill"); cf != "" {
				fill = cf
			}
			borderless, _ := el["borderless"].(bool)
			strokeAttr := stroke
			if borderless || stroke == "none" {
				strokeAttr = "none"
			}
			switch geo {
			case "ellipse", "circle":
				fmt.Fprintf(&buf, `  <ellipse cx="%.1f" cy="%.1f" rx="%.1f" ry="%.1f" fill="%s" stroke="%s" stroke-width="2.2" />`+"\n",
					x+w*0.5, y+h*0.5, w*0.5, h*0.5, html.EscapeString(fill), html.EscapeString(strokeAttr))
			case "diamond":
				fmt.Fprintf(&buf, `  <polygon points="%.1f,%.1f %.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="%s" stroke="%s" stroke-width="2.2" stroke-linejoin="round" />`+"\n",
					x+w*0.5, y, x+w, y+h*0.5, x+w*0.5, y+h, x, y+h*0.5, html.EscapeString(fill), html.EscapeString(strokeAttr))
			default:
				rx := numVal(el, "cornerRadius", 10)
				fmt.Fprintf(&buf, `  <rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" fill="%s" stroke="%s" stroke-width="2.2" />`+"\n",
					x, y, w, h, rx, html.EscapeString(fill), html.EscapeString(strokeAttr))
			}
			lbl := strVal(el, "label")
			if lbl == "" {
				lbl = strVal(el, "text")
			}
			if strings.TrimSpace(lbl) != "" {
				lc := stroke
				if c := strVal(el, "labelColor"); c != "" {
					lc = c
				}
				writeCenteredMultilineText(&buf, lbl, x+w*0.5, y+h*0.5, 16, lc, 500)
			}
		}
	}

	buf.WriteString("</svg>\n")
	return buf.Bytes(), nil
}

func resolveArrowEndpoints(
	el map[string]any,
	boxOf func(id string) (x, y, w, h float64, ok bool),
) (sx, sy, ex, ey float64) {
	ax := numVal(el, "x", 0)
	ay := numVal(el, "y", 0)
	if st, ok := el["start"].(map[string]any); ok {
		sx = ax + numVal(st, "x", 0)
		sy = ay + numVal(st, "y", 0)
	}
	if en, ok := el["end"].(map[string]any); ok {
		ex = ax + numVal(en, "x", 120)
		ey = ay + numVal(en, "y", 0)
	}

	resolvePinned := func(bind map[string]any) (px, py float64, pinned bool, bx, by, bw, bh float64, hasBox bool) {
		sid, _ := bind["shapeId"].(string)
		if sid == "" {
			return 0, 0, false, 0, 0, 0, 0, false
		}
		bx, by, bw, bh, hasBox = boxOf(sid)
		if !hasBox {
			return 0, 0, false, 0, 0, 0, 0, false
		}
		side := strings.ToLower(strings.TrimSpace(strVal(bind, "side")))
		if side == "" {
			return bx + bw*0.5, by + bh*0.5, false, bx, by, bw, bh, true
		}
		t := math.Max(0.06, math.Min(0.94, numVal(bind, "offset", 0.5)))
		const pad = 4.0
		switch side {
		case "left":
			return bx - pad, by + bh*t, true, bx, by, bw, bh, true
		case "right":
			return bx + bw + pad, by + bh*t, true, bx, by, bw, bh, true
		case "top":
			return bx + bw*t, by - pad, true, bx, by, bw, bh, true
		case "bottom":
			return bx + bw*t, by + bh + pad, true, bx, by, bw, bh, true
		default:
			return bx + bw*0.5, by + bh*0.5, false, bx, by, bw, bh, true
		}
	}

	rayBoxPerimeter := func(bx, by, bw, bh, aimX, aimY float64) (float64, float64) {
		cx, cy := bx+bw*0.5, by+bh*0.5
		dx, dy := aimX-cx, aimY-cy
		if math.Abs(dx) < 0.5 && math.Abs(dy) < 0.5 {
			return cx, cy
		}
		const pad = 4.0
		hw, hh := bw*0.5+pad, bh*0.5+pad
		tx := 1e9
		if math.Abs(dx) > 1e-6 {
			tx = hw / math.Abs(dx)
		}
		ty := 1e9
		if math.Abs(dy) > 1e-6 {
			ty = hh / math.Abs(dy)
		}
		t := math.Min(tx, ty)
		return cx + dx*t, cy + dy*t
	}

	var sPinned, sHasBox, ePinned, eHasBox bool
	var sbx, sby, sbw, sbh, ebx, eby, ebw, ebh float64
	if sb, ok := el["startBinding"].(map[string]any); ok {
		var px, py float64
		px, py, sPinned, sbx, sby, sbw, sbh, sHasBox = resolvePinned(sb)
		if sHasBox {
			sx, sy = px, py
		}
	}
	if eb, ok := el["endBinding"].(map[string]any); ok {
		var px, py float64
		px, py, ePinned, ebx, eby, ebw, ebh, eHasBox = resolvePinned(eb)
		if eHasBox {
			ex, ey = px, py
		}
	}
	aimForStartX, aimForStartY := ex, ey
	aimForEndX, aimForEndY := sx, sy
	if sHasBox && !sPinned {
		sx, sy = rayBoxPerimeter(sbx, sby, sbw, sbh, aimForStartX, aimForStartY)
	}
	if eHasBox && !ePinned {
		ex, ey = rayBoxPerimeter(ebx, eby, ebw, ebh, aimForEndX, aimForEndY)
	}
	return sx, sy, ex, ey
}

func writeCenteredMultilineText(buf *bytes.Buffer, text string, cx, cy, fs float64, fill string, weight int) {
	writeAlignedMultilineText(buf, text, cx, cy, fs, fill, weight, "middle")
}

func writeAlignedMultilineText(buf *bytes.Buffer, text string, x, y, fs float64, fill string, weight int, anchor string) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	lh := fs * 1.32
	startY := y - (float64(len(lines)-1)*lh)*0.5
	for i, line := range lines {
		fmt.Fprintf(buf, `  <text x="%.1f" y="%.1f" font-size="%.1f" font-weight="%d" font-family="sans-serif" fill="%s" text-anchor="%s" dominant-baseline="central">%s</text>`+"\n",
			x, startY+float64(i)*lh, fs, weight, html.EscapeString(fill), anchor, html.EscapeString(line))
	}
}

// ---------------------------------------------------------------------------
// Compact phone shell (< 768px, `?al_compact=1`, or __AGENTLITE_SET_COMPACT).
//
// The editor page is an embedded, compiled React bundle, so the shell is
// spliced in here. Two one-line hooks go into its App component (state bridge
// and fit override); the CSS goes right before <body>, after the injected theme
// CSS, and the shell script at the end of the body, where it runs before the
// deferred module bundle.
// ---------------------------------------------------------------------------

var composedEditorHTML = composeCompactShell(embeddedEditorHTML)

// composeCompactShell returns page unchanged unless every anchor is found
// exactly once: after a bundle rebuild that renames them, the compact shell is
// missing but the desktop editor keeps working.
func composeCompactShell(page string) string {
	if strings.Count(page, canvasBridgeAnchor) != 1 || strings.Count(page, canvasFitAnchor) != 1 {
		return page
	}
	page = strings.Replace(page, canvasBridgeAnchor, canvasBridgeJS+canvasBridgeAnchor, 1)
	page = strings.Replace(page, canvasFitAnchor, canvasFitAnchor+canvasFitJS, 1)
	bodyAt := strings.LastIndex(page, "<body>")
	bodyEnd := strings.LastIndex(page, "</body>")
	if bodyAt < 0 || bodyEnd < bodyAt {
		return embeddedEditorHTML
	}
	return page[:bodyAt] +
		"<style id=\"__al_compact_css__\">" + compactShellCSS + "</style>\n" +
		page[bodyAt:bodyEnd] +
		"<script id=\"__al_compact_js__\">(() => {\n'use strict';" + compactShellJS + "})();</script>\n" +
		page[bodyEnd:]
}

// Raw strings below must stay free of backticks.
const canvasBridgeAnchor = `return s.jsxs("div",{className:"flex h-screen w-screen flex-col overflow-hidden",children:[s.jsx("input",{ref:kl,`

const canvasBridgeJS = `R.useEffect(()=>{window.__AL_CANVAS_BRIDGE&&window.__AL_CANVAS_BRIDGE({shapes:Z,ref:Ae,selected:at,camera:pe,stage:wt,tool:Xe,canEdit:Gt&&!c,style:It,railOpen:nt,sizes:en,bounds:_n,measure:Ju,newId:De,setShapes:Pt,select:kt,setCamera:Ue,setTool:Se,setRail:zt,duplicate:je,remove:ue,fit:Tn,pickImage:()=>{kl.current&&kl.current.click()}})});`

const canvasFitAnchor = `Tn=R.useCallback(T=>{var Ye,Pn;if(T.length===0)return;`

const canvasFitJS = `if(window.__AL_CANVAS_FIT&&window.__AL_CANVAS_FIT())return;`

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
html.al-compact div.absolute.z-30.pointer-events-none[class*="bottom-"],html.al-compact .cv-panel.absolute.z-30[class*="w-[204px]"]{display:none}
html.al-compact.alc-style .cv-panel.absolute.z-30[class*="w-[204px]"]{display:block;position:fixed;top:auto!important;right:8px!important;left:8px;bottom:calc(110px + env(safe-area-inset-bottom,0px));width:auto;max-height:44vh!important;z-index:59}
html.al-compact header.topbar .lo-tb-center>.lo-top-btn{display:none}
html.al-compact .cv-panel.absolute.bottom-16{bottom:auto;top:12px}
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
/* The canvas editor is a compiled React bundle. canvasBridgeJS (spliced into its App component)
   hands over the live state and the component's own setters after every commit. */
let app = null;
let seen = {};
let waiting = null;
const captured = () => document.documentElement.hasAttribute('data-velvet-capture');
const shapes = () => app.ref.current;
const byId = () => new Map(shapes().map((s) => [s.id, s]));
const GEO = { rectangle: '矩形', ellipse: '椭圆', diamond: '判断', triangle: '三角形', hexagon: '六边形', cylinder: '数据库' };
const KIND = { note: '便签', text: '文本', frame: '画框', image: '图片', arrow: '连线' };
const TINT = { black: '#1c3247', grey: '#7a8594', 'light-violet': '#a77bff', violet: '#8b3dff', blue: '#335cbd', 'light-blue': '#4ba3e3', yellow: '#f2c138', orange: '#f29157', green: '#38b26f', 'light-green': '#7fce8f', 'light-red': '#ef8a8a', red: '#dc3c3d' };
const NEW = {
  note: { type: 'note', w: 210, h: 190, text: '' },
  frame: { type: 'frame', w: 460, h: 300, label: '新画框' },
  text: { type: 'text', w: 160, h: 34, text: '标题或说明' }
};
const wordsOf = (s) => (s.type === 'note' || s.type === 'text' ? s.text : s.type === 'image' ? s.alt : s.label) || '';
const fieldOf = (s) => (s.type === 'image' ? null : { id: s.id, value: wordsOf(s), required: s.type === 'text' });
let itemCache = { from: null, items: [] };
function items() {
  if (!app) return [];
  if (itemCache.from === shapes()) return itemCache.items;
  const groups = new Map();
  const out = [];
  for (const s of shapes()) {
    if (s.type === 'draw') continue;
    if (s.groupId) {
      if (!groups.has(s.groupId)) {
        const it = { key: 'group:' + s.groupId, ids: [], kind: '卡片', label: '', color: TINT[s.color] || '', fields: [], members: [] };
        groups.set(s.groupId, it);
        out.push(it);
      }
      const it = groups.get(s.groupId);
      it.ids.push(s.id);
      it.members.push(s);
      continue;
    }
    if (s.type === 'arrow' && !wordsOf(s).trim()) continue;
    if (s.type === 'geo' && s.lockedBackground && !wordsOf(s).trim()) continue;
    out.push({ key: s.id, ids: [s.id], kind: KIND[s.type] || GEO[s.geo] || '图形', label: wordsOf(s), color: TINT[s.color] || '', line: s.type === 'arrow', fields: [fieldOf(s)].filter(Boolean) });
  }
  for (const it of groups.values()) {
    const said = it.members.filter((s) => s.type === 'text' || wordsOf(s).trim());
    const big = (s) => s.fontSizeOverride || app.sizes[s.size] || 0;
    const lead = said.reduce((best, s) => (!best || big(s) > big(best) ? s : best), null);
    it.label = lead ? wordsOf(lead) : '';
    it.fields = said.map(fieldOf).filter(Boolean);
    delete it.members;
  }
  /* Frames first, then the order people read a board in. */
  const at = new Map(out.map((it) => [it.key, box(it)]));
  out.sort((p, q) => (q.kind === '画框') - (p.kind === '画框') || Math.round((at.get(p.key).y - at.get(q.key).y) / 80) || at.get(p.key).x - at.get(q.key).x);
  itemCache = { from: shapes(), items: out };
  return out;
}
function box(it) {
  const map = byId();
  const list = it.ids.map((id) => map.get(id)).filter(Boolean);
  const boxes = list.map((s) => app.bounds(s, map, shapes()));
  if (!boxes.length) return { x: 0, y: 0, w: 1, h: 1 };
  const x = Math.min(...boxes.map((b) => b.x));
  const y = Math.min(...boxes.map((b) => b.y));
  return { x, y, w: Math.max(...boxes.map((b) => b.x + b.w)) - x, h: Math.max(...boxes.map((b) => b.y + b.h)) - y };
}
/* Duplicate and delete read the selection from React state, so select first and act once it has landed. */
function withSelection(ids, act) {
  const same = app.selected.length === ids.length && ids.every((id) => app.selected.includes(id));
  if (same) { act(); return; }
  waiting = { ids, act };
  app.select(ids);
}
function retext(s, value) {
  if (s.type === 'note') return { ...s, text: value };
  if (s.type !== 'text') return { ...s, label: value };
  if (s.groupId) return { ...s, text: value };
  /* Same measuring rule as the inline editor on the canvas. */
  const px = s.fontSizeOverride ?? app.sizes[s.size];
  const m = app.measure(value || ' ', px, s.lineHeight ?? 1.34, s.fontWeight ?? 400);
  const w = Math.max(80, m.w);
  const x = s.align === 'center' ? s.x + s.w / 2 - w / 2 : s.align === 'right' ? s.x + s.w - w : s.x;
  return { ...s, x, text: value, w, h: Math.max(Math.round(px * 1.4), m.h) };
}
const board = alcBoard({
  panTool: 'hand',
  kinds: [['note', '便签'], ['rectangle', '矩形'], ['ellipse', '椭圆'], ['diamond', '判断'], ['cylinder', '数据库'], ['text', '文本'], ['frame', '画框'], ['image', '图片']],
  ready: () => !!app,
  stage: () => app && app.stage.current,
  tool: () => (app ? app.tool : ''),
  setTool: (t) => app && app.setTool(t),
  canEdit: () => !!app && app.canEdit,
  camera: () => app.camera.current,
  setCamera: (c) => { app.camera.current = c; app.setCamera(c); },
  desktopFit: () => app.fit(shapes()),
  allBoxes: () => { const map = byId(); return shapes().map((s) => app.bounds(s, map, shapes())); },
  items, box,
  selected: () => (app ? app.selected : []),
  select: (ids) => app.select(ids),
  setText: (id, value, first) => app.setShapes(shapes().map((s) => (s.id === id ? retext(s, value) : s)), first),
  add: (kind, at) => {
    if (kind === 'image') { app.pickImage(); return ''; }
    const st = app.style;
    const seed = NEW[kind] || { type: 'geo', geo: kind, w: 200, h: 100, fill: st.fill === 'none' ? 'semi' : st.fill, dash: st.dash, borderless: st.borderless, label: '新节点' };
    const shift = shapes().length % 5 * 18;
    const id = app.newId(kind === 'note' || kind === 'text' || kind === 'frame' ? kind : 'geo');
    const made = { id, ...seed, x: Math.round(at.x - seed.w / 2 + shift), y: Math.round(at.y - seed.h / 2 + shift), rotation: 0, color: kind === 'note' && st.color === 'black' ? 'yellow' : st.color, size: st.size, opacity: 1 };
    if (kind !== 'frame') made.font = st.font;
    app.setShapes(kind === 'frame' ? [made, ...shapes()] : [...shapes(), made], true);
    app.select([id]);
    return id;
  },
  duplicate: (ids) => withSelection(ids, () => app.duplicate()),
  remove: (ids) => withSelection(ids, () => app.remove())
});
/* Called for every fit the editor asks for; false means "use the desktop fit". */
window.__AL_CANVAS_FIT = function () {
  if (!app || captured()) return false;
  if (!alc.on) { board.markDesktop(); return false; }
  requestAnimationFrame(() => board.fitAll(false));
  return true;
};
window.__AL_CANVAS_BRIDGE = function (next) {
  const first = !app;
  app = next;
  if (first) {
    board.watch(app.stage.current);
    alc.parkRail(null, () => app.setRail(true), () => app.railOpen, () => app.setRail(false));
    if (alc.on && !captured()) app.setTool('hand');
  }
  if (waiting && waiting.ids.length === app.selected.length && waiting.ids.every((id) => app.selected.includes(id))) {
    const act = waiting.act;
    waiting = null;
    queueMicrotask(act);
  }
  const now = { shapes: app.shapes, selected: app.selected, tool: app.tool, canEdit: app.canEdit };
  if (Object.keys(now).some((k) => now[k] !== seen[k])) { seen = now; board.refresh(); }
  if (window.__AL_SEM_SYNC) window.__AL_SEM_SYNC(app);
};
alc.apply();
`
