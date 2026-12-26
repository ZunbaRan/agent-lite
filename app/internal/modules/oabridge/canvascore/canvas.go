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
	return embeddedEditorHTML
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
