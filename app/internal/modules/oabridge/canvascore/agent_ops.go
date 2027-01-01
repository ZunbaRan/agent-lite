package canvascore

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func loadDiskCanvasElements(absRoot string) (map[string]any, []string, map[string]map[string]any, error) {
	metaPath := filepath.Join(absRoot, "db", "canvas", "meta.json")
	metaRaw, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read %s: %w", metaPath, err)
	}
	var meta map[string]any
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return nil, nil, nil, err
	}
	var order []string
	if rawOrd, ok := meta["order"].([]any); ok {
		for _, v := range rawOrd {
			if s, ok := v.(string); ok && s != "" {
				order = append(order, s)
			}
		}
	}

	elemsDir := filepath.Join(absRoot, "db", "elements")
	entries, _ := os.ReadDir(elemsDir)
	elems := map[string]map[string]any{}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		id := strings.TrimSuffix(ent.Name(), ".json")
		raw, rerr := os.ReadFile(filepath.Join(elemsDir, ent.Name()))
		if rerr != nil {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(raw, &obj) == nil && obj != nil {
			obj["id"] = id
			elems[id] = obj
		}
	}
	return meta, order, elems, nil
}

func saveDiskCanvasElements(absRoot string, meta map[string]any, orderedShapes []map[string]any, replace bool) ([]string, error) {
	elemsDir := filepath.Join(absRoot, "db", "elements")
	if err := os.MkdirAll(elemsDir, 0o755); err != nil {
		return nil, err
	}
	if replace {
		entries, _ := os.ReadDir(elemsDir)
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".json") {
				_ = os.Remove(filepath.Join(elemsDir, ent.Name()))
			}
		}
	}

	var existingOrder []string
	if !replace {
		if rawOrd, ok := meta["order"].([]any); ok {
			for _, v := range rawOrd {
				if s, ok := v.(string); ok && s != "" {
					existingOrder = append(existingOrder, s)
				}
			}
		}
	}

	seen := map[string]bool{}
	finalOrder := make([]string, 0, len(existingOrder)+len(orderedShapes))
	for _, id := range existingOrder {
		if !seen[id] {
			seen[id] = true
			finalOrder = append(finalOrder, id)
		}
	}

	writtenIDs := make([]string, 0, len(orderedShapes))
	for i, sh := range orderedShapes {
		id, _ := sh["id"].(string)
		id = strings.TrimSpace(id)
		if id == "" {
			id = fmt.Sprintf("el_%d", i+1)
		}
		sh["id"] = id
		if err := writeJSONDoc(filepath.Join(elemsDir, id+".json"), sh); err != nil {
			return nil, err
		}
		writtenIDs = append(writtenIDs, id)
		if !seen[id] {
			seen[id] = true
			finalOrder = append(finalOrder, id)
		}
	}

	meta["order"] = finalOrder
	if meta["v"] == nil {
		meta["v"] = 1
	}
	if err := writeJSONDoc(filepath.Join(absRoot, "db", "canvas", "meta.json"), meta); err != nil {
		return nil, err
	}
	return writtenIDs, nil
}

// Summarize returns a token-efficient semantic overview of a Velvet Canvas folder for Agents/@Agent.
func Summarize(absRoot string) (map[string]any, error) {
	meta, order, elems, err := loadDiskCanvasElements(absRoot)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var ids []string
	for _, id := range order {
		if elems[id] != nil && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for id := range elems {
		if !seen[id] {
			ids = append(ids, id)
		}
	}

	var frames, nodes, edges []map[string]any
	drawCount := 0

	shapeLabel := func(el map[string]any) string {
		if l := strVal(el, "label"); l != "" {
			return l
		}
		return strVal(el, "text")
	}

	for _, id := range ids {
		el := elems[id]
		typ := strings.ToLower(strVal(el, "type"))
		switch typ {
		case "draw", "highlight", "stroke":
			drawCount++
		case "frame", "container":
			frames = append(frames, map[string]any{
				"id":    id,
				"label": shapeLabel(el),
				"x":     math.Round(numVal(el, "x", 0)),
				"y":     math.Round(numVal(el, "y", 0)),
				"w":     math.Round(numVal(el, "w", 0)),
				"h":     math.Round(numVal(el, "h", 0)),
			})
		case "arrow", "line":
			var fromID, toID string
			if sb, ok := el["startBinding"].(map[string]any); ok {
				fromID, _ = sb["shapeId"].(string)
			}
			if eb, ok := el["endBinding"].(map[string]any); ok {
				toID, _ = eb["shapeId"].(string)
			}
			edges = append(edges, map[string]any{
				"id":      id,
				"from":    fromID,
				"to":      toID,
				"label":   shapeLabel(el),
				"routing": strVal(el, "routing"),
			})
		default:
			entry := map[string]any{
				"id":    id,
				"type":  typ,
				"text":  shapeLabel(el),
				"color": strVal(el, "color"),
				"x":     math.Round(numVal(el, "x", 0)),
				"y":     math.Round(numVal(el, "y", 0)),
				"w":     math.Round(numVal(el, "w", 0)),
				"h":     math.Round(numVal(el, "h", 0)),
			}
			if g := strVal(el, "groupId"); g != "" {
				entry["groupId"] = g
			}
			if sl := strVal(el, "lockedDensity"); sl != "" {
				entry["semanticLock"] = sl
				entry["lockedDensity"] = sl
			} else if sl := strVal(el, "semanticLock"); sl != "" {
				entry["semanticLock"] = sl
				entry["lockedDensity"] = sl
			}
			nodes = append(nodes, entry)
		}
	}

	return map[string]any{
		"ok":                  true,
		"title":               strVal(meta, "title"),
		"totalShapes":         len(ids),
		"frames":              frames,
		"nodes":               nodes,
		"edges":               edges,
		"freehandStrokeCount": drawCount,
	}, nil
}

// LayoutSpec defines a declarative topological diagram for `artifact_studio canvas_layout`.
type LayoutSpec struct {
	Title     string `json:"title"`
	Direction string `json:"direction"` // "LR" (default) or "TB"
	Routing   string `json:"routing"`   // "elbow" | "curved" | "straight"
	Frame     bool   `json:"frame"`
	Nodes     []struct {
		ID    string  `json:"id"`
		Label string  `json:"label"`
		Kind  string  `json:"kind"` // rectangle | ellipse | diamond | hexagon | cylinder | note
		Color string  `json:"color"`
		Fill  string  `json:"fill"`
		W     float64 `json:"w"`
		H     float64 `json:"h"`
	} `json:"nodes"`
	Edges []struct {
		ID      string `json:"id"`
		From    string `json:"from"`
		To      string `json:"to"`
		Label   string `json:"label"`
		Color   string `json:"color"`
		Routing string `json:"routing"`
		Dashed  bool   `json:"dashed"`
	} `json:"edges"`
}

// ApplyLayout computes a clean layered graph layout (LR or TB) and writes atomic element JSON files.
func ApplyLayout(absRoot string, specJSON []byte, replace bool) (map[string]any, error) {
	var spec LayoutSpec
	if err := json.Unmarshal(specJSON, &spec); err != nil {
		return nil, fmt.Errorf("invalid layout JSON: %w", err)
	}
	if len(spec.Nodes) == 0 {
		return nil, errors.New("layout spec requires at least 1 node")
	}
	meta, _, _, err := loadDiskCanvasElements(absRoot)
	if err != nil {
		return nil, err
	}

	dir := strings.ToUpper(strings.TrimSpace(spec.Direction))
	if dir != "TB" {
		dir = "LR"
	}
	specRouting := strings.ToLower(strings.TrimSpace(spec.Routing))

	// Compute topological layers via Kahn / longest-path rank
	inDeg := map[string]int{}
	adj := map[string][]string{}
	rank := map[string]int{}
	orderIdx := map[string]int{}
	for i, n := range spec.Nodes {
		orderIdx[n.ID] = i
		inDeg[n.ID] = 0
	}
	for _, e := range spec.Edges {
		if _, ok := orderIdx[e.From]; !ok {
			continue
		}
		if _, ok := orderIdx[e.To]; !ok {
			continue
		}
		adj[e.From] = append(adj[e.From], e.To)
		inDeg[e.To]++
	}
	var queue []string
	for _, n := range spec.Nodes {
		if inDeg[n.ID] == 0 {
			queue = append(queue, n.ID)
		}
	}
	visited := map[string]bool{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited[cur] = true
		for _, nxt := range adj[cur] {
			if rank[cur]+1 > rank[nxt] {
				rank[nxt] = rank[cur] + 1
			}
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				queue = append(queue, nxt)
			}
		}
	}
	for _, n := range spec.Nodes {
		if !visited[n.ID] {
			rank[n.ID] = 0
		}
	}

	layers := map[int][]int{}
	maxRank := 0
	for i, n := range spec.Nodes {
		r := rank[n.ID]
		if r > maxRank {
			maxRank = r
		}
		layers[r] = append(layers[r], i)
	}

	startX, startY := 140.0, 160.0
	gapMain, gapCross := 130.0, 64.0
	nodePos := make([]struct{ x, y, w, h float64 }, len(spec.Nodes))

	cursorMain := 0.0
	for r := 0; r <= maxRank; r++ {
		idxs := layers[r]
		if len(idxs) == 0 {
			continue
		}
		maxMainDim := 0.0
		totalCross := 0.0
		for k, idx := range idxs {
			nd := spec.Nodes[idx]
			w := nd.W
			if w <= 0 {
				w = 210
			}
			h := nd.H
			if h <= 0 {
				h = 96
			}
			nodePos[idx].w = w
			nodePos[idx].h = h
			if dir == "LR" {
				if w > maxMainDim {
					maxMainDim = w
				}
				totalCross += h
			} else {
				if h > maxMainDim {
					maxMainDim = h
				}
				totalCross += w
			}
			if k > 0 {
				totalCross += gapCross
			}
		}

		cursorCross := -totalCross * 0.5
		for _, idx := range idxs {
			if dir == "LR" {
				nodePos[idx].x = startX + cursorMain
				nodePos[idx].y = startY + 180 + cursorCross
				cursorCross += nodePos[idx].h + gapCross
			} else {
				nodePos[idx].x = startX + 340 + cursorCross
				nodePos[idx].y = startY + cursorMain
				cursorCross += nodePos[idx].w + gapCross
			}
		}
		cursorMain += maxMainDim + gapMain
	}

	// Normalize minX/minY to positive coordinates
	minX, minY, maxX, maxY := 1e9, 1e9, -1e9, -1e9
	for i := range nodePos {
		if nodePos[i].x < minX {
			minX = nodePos[i].x
		}
		if nodePos[i].y < minY {
			minY = nodePos[i].y
		}
	}
	shiftX := 140.0 - minX
	shiftY := 160.0 - minY
	for i := range nodePos {
		nodePos[i].x = math.Round(nodePos[i].x + shiftX)
		nodePos[i].y = math.Round(nodePos[i].y + shiftY)
		if nodePos[i].x+nodePos[i].w > maxX {
			maxX = nodePos[i].x + nodePos[i].w
		}
		if nodePos[i].y+nodePos[i].h > maxY {
			maxY = nodePos[i].y + nodePos[i].h
		}
	}

	var out []map[string]any
	if spec.Frame || spec.Title != "" {
		frameTitle := spec.Title
		if frameTitle == "" {
			frameTitle = strVal(meta, "title")
		}
		out = append(out, map[string]any{
			"id":       "frame_layout",
			"type":     "frame",
			"x":        80,
			"y":        96,
			"w":        math.Round(maxX - 80 + 64),
			"h":        math.Round(maxY - 96 + 64),
			"rotation": 0,
			"color":    "black",
			"size":     "m",
			"opacity":  1,
			"label":    frameTitle,
		})
	}

	for i, nd := range spec.Nodes {
		col := nd.Color
		if col == "" {
			col = "blue"
		}
		fill := nd.Fill
		if fill == "" {
			fill = "semi"
		}
		kind := strings.ToLower(strings.TrimSpace(nd.Kind))
		if kind == "note" || kind == "sticky" {
			out = append(out, map[string]any{
				"id":       nd.ID,
				"type":     "note",
				"x":        nodePos[i].x,
				"y":        nodePos[i].y,
				"w":        nodePos[i].w,
				"h":        nodePos[i].h,
				"rotation": 0,
				"color":    col,
				"size":     "m",
				"font":     "sans",
				"opacity":  1,
				"text":     nd.Label,
			})
			continue
		}
		if kind == "" || kind == "rect" {
			kind = "rectangle"
		}
		sh := map[string]any{
			"id":       nd.ID,
			"type":     "geo",
			"geo":      kind,
			"x":        nodePos[i].x,
			"y":        nodePos[i].y,
			"w":        nodePos[i].w,
			"h":        nodePos[i].h,
			"rotation": 0,
			"color":    col,
			"fill":     fill,
			"dash":     "solid",
			"size":     "m",
			"font":     "sans",
			"opacity":  1,
			"label":    nd.Label,
		}
		if kind == "pill" {
			sh["geo"] = "rectangle"
			sh["cornerRadius"] = 999
		}
		out = append(out, sh)
	}

	pairCount := map[string]int{}
	for _, ed := range spec.Edges {
		if _, ok := orderIdx[ed.From]; !ok {
			continue
		}
		if _, ok := orderIdx[ed.To]; !ok {
			continue
		}
		a, b := ed.From, ed.To
		if a > b {
			a, b = b, a
		}
		pairCount[a+"::"+b]++
	}

	pairSeen := map[string]int{}
	for i, ed := range spec.Edges {
		fi, okF := orderIdx[ed.From]
		ti, okT := orderIdx[ed.To]
		if !okF || !okT {
			continue
		}
		eid := ed.ID
		if eid == "" {
			eid = fmt.Sprintf("edge_%d", i+1)
		}
		fcx := nodePos[fi].x + nodePos[fi].w*0.5
		fcy := nodePos[fi].y + nodePos[fi].h*0.5
		tcx := nodePos[ti].x + nodePos[ti].w*0.5
		tcy := nodePos[ti].y + nodePos[ti].h*0.5
		dx := tcx - fcx
		dy := tcy - fcy

		a, b := ed.From, ed.To
		if a > b {
			a, b = b, a
		}
		pkey := a + "::" + b
		pIdx := pairSeen[pkey]
		pairSeen[pkey] = pIdx + 1
		hasParallel := pairCount[pkey] > 1

		isCollinearForward := (dir == "TB" && math.Abs(dx) <= 36 && dy > 0 && rank[ed.To] == rank[ed.From]+1) ||
			(dir == "LR" && math.Abs(dy) <= 36 && dx > 0 && rank[ed.To] == rank[ed.From]+1)

		rt := strings.ToLower(strings.TrimSpace(ed.Routing))
		if rt == "" {
			rt = specRouting
		}
		bend := 0.0
		if hasParallel && rt != "elbow" {
			rt = "curved"
			if pIdx%2 == 0 {
				bend = 34
			} else {
				bend = -34
			}
		} else if rt == "" {
			if isCollinearForward {
				rt = "straight"
				bend = 0
			} else {
				rt = "elbow"
				bend = 0
			}
		} else if rt == "curved" {
			if isCollinearForward {
				rt = "straight"
				bend = 0
			} else {
				bend = 26
			}
		}

		// Compute natural cardinal ports (`top` / `right` / `bottom` / `left`) so decision diamonds & flowchart steps connect at crisp tips
		var startSide, endSide string
		if dir == "TB" {
			if dy > 20 && math.Abs(dx) <= 36 {
				startSide, endSide = "bottom", "top"
			} else if dx > 36 {
				startSide = "right"
				if dy > 36 {
					endSide = "top"
				} else {
					endSide = "left"
				}
			} else if dx < -36 {
				startSide = "left"
				if dy > 36 {
					endSide = "top"
				} else {
					endSide = "right"
				}
			} else {
				if dx >= 0 {
					startSide, endSide = "right", "right"
				} else {
					startSide, endSide = "left", "left"
				}
			}
		} else {
			if dx > 20 && math.Abs(dy) <= 36 {
				startSide, endSide = "right", "left"
			} else if dy > 36 {
				startSide = "bottom"
				if dx > 36 {
					endSide = "left"
				} else {
					endSide = "top"
				}
			} else if dy < -36 {
				startSide = "top"
				if dx > 36 {
					endSide = "left"
				} else {
					endSide = "bottom"
				}
			} else {
				if dy >= 0 {
					startSide, endSide = "bottom", "bottom"
				} else {
					startSide, endSide = "top", "top"
				}
			}
		}

		col := ed.Color
		if col == "" {
			col = "black"
		}
		dash := "solid"
		if ed.Dashed {
			dash = "dashed"
		}
		out = append(out, map[string]any{
			"id":   eid,
			"type": "arrow",
			"x":    0,
			"y":    0,
			"start": map[string]any{
				"x": fcx,
				"y": fcy,
			},
			"end": map[string]any{
				"x": tcx,
				"y": tcy,
			},
			"bend":           bend,
			"routing":        rt,
			"color":          col,
			"dash":           dash,
			"size":           "m",
			"font":           "sans",
			"opacity":        1,
			"label":          ed.Label,
			"startBinding":   map[string]any{"shapeId": ed.From, "anchor": []float64{0.5, 0.5}, "side": startSide, "offset": 0.5},
			"endBinding":     map[string]any{"shapeId": ed.To, "anchor": []float64{0.5, 0.5}, "side": endSide, "offset": 0.5},
			"arrowheadStart": "none",
			"arrowheadEnd":   "triangle",
		})
	}

	written, err := saveDiskCanvasElements(absRoot, meta, out, replace)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":           true,
		"createdCount": len(written),
		"ids":          written,
	}, nil
}

// BriefingSpec defines an executive/legal entity-card grid diagram (`artifact_studio canvas_briefing`).
type BriefingSpec struct {
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Columns  int    `json:"columns"`
	Cards    []struct {
		ID      string `json:"id"`
		Row     int    `json:"row"`
		Col     int    `json:"col"`
		Eyebrow string `json:"eyebrow"`
		Title   string `json:"title"`
		Footer  string `json:"footer"`
		Tone    string `json:"tone"` // slate | teal | violet | amber | blue
	} `json:"cards"`
	Edges []struct {
		From     string `json:"from"`
		To       string `json:"to"`
		Label    string `json:"label"`
		Sublabel string `json:"sublabel"`
		Tone     string `json:"tone"`
	} `json:"edges"`
}

var briefingTones = map[string]struct {
	bg, accent, eyebrow, title string
	colorName                  string
}{
	"slate":  {"#e6ecf2", "#1e293b", "#334155", "#0f172a", "black"},
	"teal":   {"#dff3ee", "#0f766e", "#0f766e", "#0f172a", "green"},
	"violet": {"#ece9fe", "#4f46e5", "#4338ca", "#0f172a", "violet"},
	"amber":  {"#fef3c7", "#b45309", "#b45309", "#0f172a", "orange"},
	"blue":   {"#e0ecff", "#1d4ed8", "#1d4ed8", "#0f172a", "blue"},
}

// ApplyBriefing generates a publication-grade grouped Entity Card briefing diagram.
func ApplyBriefing(absRoot string, specJSON []byte, replace bool) (map[string]any, error) {
	var spec BriefingSpec
	if err := json.Unmarshal(specJSON, &spec); err != nil {
		return nil, fmt.Errorf("invalid briefing JSON: %w", err)
	}
	meta, _, _, err := loadDiskCanvasElements(absRoot)
	if err != nil {
		return nil, err
	}
	cols := spec.Columns
	if cols <= 0 {
		cols = 2
	}
	cardW := 340.0
	colGap := 220.0
	rowGap := 78.0
	totalW := math.Max(920, float64(cols)*cardW+float64(cols-1)*colGap+120)

	var out []map[string]any
	// Header Banner Group
	hdrGrp := "grp_header"
	out = append(out,
		map[string]any{
			"id": "hdr_bg", "groupId": hdrGrp, "type": "geo", "geo": "rectangle",
			"x": 60, "y": 40, "w": totalW, "h": 74,
			"color": "black", "fill": "solid", "dash": "solid", "size": "m", "font": "sans", "opacity": 1,
			"borderless": true, "cornerRadius": 0, "customFill": "#0f2537", "label": "",
		},
		map[string]any{
			"id": "hdr_title", "groupId": hdrGrp, "type": "text",
			"x": 96, "y": 57, "w": totalW * 0.58, "h": 40,
			"color": "black", "size": "l", "font": "sans", "opacity": 1,
			"align": "left", "fontWeight": 700, "fontSizeOverride": 28, "customColor": "#ffffff",
			"text": spec.Title,
		},
	)
	if strings.TrimSpace(spec.Subtitle) != "" {
		out = append(out, map[string]any{
			"id": "hdr_sub", "groupId": hdrGrp, "type": "text",
			"x": 60 + totalW - 380, "y": 65, "w": 344, "h": 28,
			"color": "black", "size": "s", "font": "sans", "opacity": 1,
			"align": "right", "fontWeight": 400, "fontSizeOverride": 15, "customColor": "#e2e8f0",
			"text": spec.Subtitle,
		})
	}

	cardMainID := map[string]string{}
	cardCenter := map[string][2]float64{}
	for idx, c := range spec.Cards {
		row := c.Row
		col := c.Col
		if row == 0 && col == 0 && idx > 0 {
			row = idx / cols
			col = idx % cols
		}
		tone, ok := briefingTones[strings.ToLower(c.Tone)]
		if !ok {
			tone = briefingTones["slate"]
		}
		cardH := 92.0
		if strings.TrimSpace(c.Footer) != "" {
			cardH = 132.0
		}
		x := 120.0 + float64(col)*(cardW+colGap)
		y := 160.0 + float64(row)*(110.0+rowGap)
		gid := "grp_card_" + c.ID
		bgID := "card_" + c.ID
		cardMainID[c.ID] = bgID
		cardCenter[c.ID] = [2]float64{x + cardW*0.5, y + cardH*0.5}

		out = append(out,
			map[string]any{
				"id": bgID, "groupId": gid, "type": "geo", "geo": "rectangle",
				"x": x, "y": y, "w": cardW, "h": cardH,
				"color": tone.colorName, "fill": "solid", "dash": "solid", "size": "m", "font": "sans", "opacity": 1,
				"borderless": true, "cornerRadius": 0, "customFill": tone.bg, "label": "",
			},
			map[string]any{
				"id": bgID + "_bar", "groupId": gid, "type": "geo", "geo": "rectangle",
				"x": x, "y": y, "w": 5, "h": cardH,
				"color": tone.colorName, "fill": "solid", "dash": "solid", "size": "m", "font": "sans", "opacity": 1,
				"borderless": true, "cornerRadius": 0, "customFill": tone.accent, "label": "",
			},
			map[string]any{
				"id": bgID + "_eye", "groupId": gid, "type": "text",
				"x": x + 16, "y": y + 14, "w": cardW - 28, "h": 22,
				"color": tone.colorName, "size": "s", "font": "sans", "opacity": 1,
				"align": "center", "fontWeight": 500, "fontSizeOverride": 13.5, "customColor": tone.eyebrow,
				"text": c.Eyebrow,
			},
			map[string]any{
				"id": bgID + "_ttl", "groupId": gid, "type": "text",
				"x": x + 16, "y": y + 42, "w": cardW - 28, "h": 30,
				"color": "black", "size": "m", "font": "sans", "opacity": 1,
				"align": "center", "fontWeight": 700, "fontSizeOverride": 19, "customColor": tone.title,
				"text": c.Title,
			},
		)
		if strings.TrimSpace(c.Footer) != "" {
			out = append(out, map[string]any{
				"id": bgID + "_ftr", "groupId": gid, "type": "text",
				"x": x + 16, "y": y + 80, "w": cardW - 28, "h": 42,
				"color": tone.colorName, "size": "s", "font": "sans", "opacity": 1,
				"align": "center", "fontWeight": 400, "fontSizeOverride": 12.5, "customColor": tone.eyebrow,
				"text": c.Footer,
			})
		}
	}

	for i, ed := range spec.Edges {
		fID := cardMainID[ed.From]
		tID := cardMainID[ed.To]
		if fID == "" || tID == "" {
			continue
		}
		tone, ok := briefingTones[strings.ToLower(ed.Tone)]
		if !ok {
			tone = briefingTones["violet"]
		}
		fc := cardCenter[ed.From]
		tc := cardCenter[ed.To]
		placement := "inline"
		if strings.TrimSpace(ed.Sublabel) != "" {
			placement = "split"
		}
		out = append(out, map[string]any{
			"id":             fmt.Sprintf("br_edge_%d", i+1),
			"type":           "arrow",
			"x":              0,
			"y":              0,
			"start":          map[string]any{"x": fc[0], "y": fc[1]},
			"end":            map[string]any{"x": tc[0], "y": tc[1]},
			"bend":           0,
			"routing":        "elbow",
			"cornerRadius":   0,
			"color":          tone.colorName,
			"customColor":    tone.accent,
			"dash":           "solid",
			"size":           "s",
			"font":           "sans",
			"opacity":        1,
			"label":          ed.Label,
			"sublabel":       ed.Sublabel,
			"labelPlacement": placement,
			"startBinding":   map[string]any{"shapeId": fID, "anchor": []float64{0.5, 0.5}},
			"endBinding":     map[string]any{"shapeId": tID, "anchor": []float64{0.5, 0.5}},
			"arrowheadStart": "none",
			"arrowheadEnd":   "triangle",
		})
	}

	written, err := saveDiskCanvasElements(absRoot, meta, out, replace)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":           true,
		"createdCount": len(written),
		"ids":          written,
	}, nil
}

// TimelineSpec defines a chronological timeline exhibit (`artifact_studio canvas_timeline`).
type TimelineSpec struct {
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Events   []struct {
		Date      string `json:"date"`
		Title     string `json:"title"`
		Detail    string `json:"detail"`
		Tone      string `json:"tone"`      // teal | violet | amber | slate
		Highlight string `json:"highlight"` // "" | "violet" | "amber" | "teal"
	} `json:"events"`
}

// ApplyTimeline builds a clean chronological timeline exhibit with atomic Velvet shapes.
func ApplyTimeline(absRoot string, specJSON []byte, replace bool) (map[string]any, error) {
	var spec TimelineSpec
	if err := json.Unmarshal(specJSON, &spec); err != nil {
		return nil, fmt.Errorf("invalid timeline JSON: %w", err)
	}
	if len(spec.Events) == 0 {
		return nil, errors.New("timeline spec requires at least 1 event")
	}
	meta, _, _, err := loadDiskCanvasElements(absRoot)
	if err != nil {
		return nil, err
	}

	width := 1040.0
	spineX := 275.0
	startY := 162.0
	rowStep := 62.0

	var out []map[string]any
	hdrGrp := "grp_tl_header"
	out = append(out,
		map[string]any{
			"id": "tl_hdr_bg", "groupId": hdrGrp, "type": "geo", "geo": "rectangle",
			"x": 60, "y": 40, "w": width, "h": 72,
			"color": "black", "fill": "solid", "dash": "solid", "size": "m", "font": "sans", "opacity": 1,
			"borderless": true, "cornerRadius": 0, "customFill": "#0f2537", "label": "",
		},
		map[string]any{
			"id": "tl_hdr_title", "groupId": hdrGrp, "type": "text",
			"x": 96, "y": 56, "w": 560, "h": 40,
			"color": "black", "size": "l", "font": "sans", "opacity": 1,
			"align": "left", "fontWeight": 700, "fontSizeOverride": 28, "customColor": "#ffffff",
			"text": spec.Title,
		},
	)
	if strings.TrimSpace(spec.Subtitle) != "" {
		out = append(out, map[string]any{
			"id": "tl_hdr_sub", "groupId": hdrGrp, "type": "text",
			"x": 60 + width - 380, "y": 64, "w": 344, "h": 28,
			"color": "black", "size": "s", "font": "sans", "opacity": 1,
			"align": "right", "fontWeight": 400, "fontSizeOverride": 15, "customColor": "#e2e8f0",
			"text": spec.Subtitle,
		})
	}

	// Highlight bands behind emphasized rows
	for i, ev := range spec.Events {
		if strings.TrimSpace(ev.Highlight) == "" {
			continue
		}
		tone, ok := briefingTones[strings.ToLower(ev.Highlight)]
		if !ok {
			tone = briefingTones["violet"]
		}
		ry := startY + float64(i)*rowStep
		out = append(out, map[string]any{
			"id": fmt.Sprintf("tl_band_%d", i+1), "type": "geo", "geo": "rectangle",
			"x": 84, "y": ry - 22, "w": width - 48, "h": 52,
			"color": tone.colorName, "fill": "solid", "dash": "solid", "size": "m", "font": "sans", "opacity": 1,
			"borderless": true, "cornerRadius": 0, "customFill": tone.bg, "lockedBackground": true, "label": "",
		})
	}

	// Vertical spine line
	lastY := startY + float64(len(spec.Events)-1)*rowStep
	if len(spec.Events) > 1 {
		out = append(out, map[string]any{
			"id": "tl_spine", "type": "arrow", "x": 0, "y": 0,
			"start": map[string]any{"x": spineX, "y": startY},
			"end":   map[string]any{"x": spineX, "y": lastY},
			"bend":  0, "routing": "straight", "color": "grey", "customColor": "#94a3b8",
			"dash": "solid", "size": "s", "font": "sans", "opacity": 1, "label": "",
			"startBinding": nil, "endBinding": nil, "arrowheadStart": "none", "arrowheadEnd": "none",
		})
	}

	// Event rings & date/title/detail columns
	for i, ev := range spec.Events {
		ry := startY + float64(i)*rowStep
		tone, ok := briefingTones[strings.ToLower(ev.Tone)]
		if !ok {
			tone = briefingTones["violet"]
		}
		gid := fmt.Sprintf("grp_tl_row_%d", i+1)
		out = append(out,
			map[string]any{
				"id": fmt.Sprintf("tl_date_%d", i+1), "groupId": gid, "type": "text",
				"x": 88, "y": ry - 11, "w": 168, "h": 24,
				"color": "black", "size": "s", "font": "sans", "opacity": 1,
				"align": "right", "fontWeight": 700, "fontSizeOverride": 14.5, "customColor": "#0f172a",
				"text": ev.Date,
			},
			map[string]any{
				"id": fmt.Sprintf("tl_ring_%d", i+1), "groupId": gid, "type": "geo", "geo": "ellipse",
				"x": spineX - 7, "y": ry - 7, "w": 14, "h": 14,
				"color": tone.colorName, "fill": "solid", "dash": "solid", "size": "s", "font": "sans", "opacity": 1,
				"customFill": "#ffffff", "customStroke": tone.accent, "strokeWidthOverride": 2.4, "label": "",
			},
			map[string]any{
				"id": fmt.Sprintf("tl_ttl_%d", i+1), "groupId": gid, "type": "text",
				"x": spineX + 24, "y": ry - 12, "w": 236, "h": 26,
				"color": tone.colorName, "size": "m", "font": "sans", "opacity": 1,
				"align": "left", "fontWeight": 700, "fontSizeOverride": 16, "customColor": tone.accent,
				"text": ev.Title,
			},
			map[string]any{
				"id": fmt.Sprintf("tl_dtl_%d", i+1), "groupId": gid, "type": "text",
				"x": spineX + 276, "y": ry - 11, "w": 520, "h": 34,
				"color": "black", "size": "s", "font": "sans", "opacity": 1,
				"align": "left", "fontWeight": 400, "fontSizeOverride": 14, "customColor": "#1e293b",
				"text": ev.Detail,
			},
		)
	}

	written, err := saveDiskCanvasElements(absRoot, meta, out, replace)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":           true,
		"createdCount": len(written),
		"ids":          written,
	}, nil
}

// LintAndFix inspects a Velvet Canvas folder for ungrouped compound cards, dangling arrows, and box overlaps, optionally auto-fixing all of them on disk.
func LintAndFix(absRoot string, autoFix bool) (map[string]any, error) {
	meta, order, elems, err := loadDiskCanvasElements(absRoot)
	if err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(elems))
	for id := range elems {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	elemDims := func(el map[string]any) (x, y, w, h float64) {
		x = numVal(el, "x", 0)
		y = numVal(el, "y", 0)
		w = numVal(el, "w", numVal(el, "width", 0))
		h = numVal(el, "h", numVal(el, "height", 0))
		return x, y, w, h
	}

	var issues []map[string]any
	fixedCount := 0

	// Pass 1: Auto-lock giant backdrop boards (>= 860x440 enclosing >= 3 other shapes)
	for _, id := range ids {
		el := elems[id]
		if strings.ToLower(strVal(el, "type")) != "geo" {
			continue
		}
		if locked, _ := el["lockedBackground"].(bool); locked || strVal(el, "groupId") != "" {
			continue
		}
		if strings.TrimSpace(strVal(el, "label")) != "" {
			continue
		}
		bx, by, bw, bh := elemDims(el)
		if bw < 860 || bh < 440 {
			continue
		}
		enclosed := 0
		for _, oid := range ids {
			if oid == id {
				continue
			}
			ox, oy, ow, oh := elemDims(elems[oid])
			if ow <= 0 || oh <= 0 {
				continue
			}
			cx, cy := ox+ow*0.5, oy+oh*0.5
			if cx >= bx && cx <= bx+bw && cy >= by && cy <= by+bh {
				enclosed++
			}
		}
		if enclosed >= 3 {
			if autoFix {
				el["lockedBackground"] = true
				fixedCount++
			} else {
				issues = append(issues, map[string]any{
					"code":     "unlocked_backdrop_board",
					"shapeIds": []string{id},
					"message":  fmt.Sprintf("背景底板 %s (%.0fx%.0f) 未标记 lockedBackground，容易误选拖动", id, bw, bh),
				})
			}
		}
	}

	// Pass 2: Detect & auto-group ungrouped compound Entity Cards & Header Banners
	type candCard struct {
		id         string
		x, y, w, h float64
		area       float64
	}
	var cands []candCard
	for _, id := range ids {
		el := elems[id]
		if strings.ToLower(strVal(el, "type")) != "geo" {
			continue
		}
		if locked, _ := el["lockedBackground"].(bool); locked || strVal(el, "groupId") != "" {
			continue
		}
		x, y, w, h := elemDims(el)
		if w < 110 || h < 36 || (w >= 920 && h >= 320) {
			continue
		}
		cands = append(cands, candCard{id: id, x: x, y: y, w: w, h: h, area: w * h})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].area < cands[j].area })

	claimed := map[string]bool{}
	for _, cd := range cands {
		if claimed[cd.id] {
			continue
		}
		var members []string
		hasText := false
		for _, oid := range ids {
			if oid == cd.id || claimed[oid] {
				continue
			}
			other := elems[oid]
			if strVal(other, "groupId") != "" {
				continue
			}
			otyp := strings.ToLower(strVal(other, "type"))
			ox, oy, ow, oh := elemDims(other)
			if otyp == "text" {
				if ow <= 0 {
					ow = 120
				}
				if oh <= 0 {
					oh = 24
				}
				cx, cy := ox+ow*0.5, oy+oh*0.5
				if cx >= cd.x-8 && cx <= cd.x+cd.w+8 && cy >= cd.y-8 && cy <= cd.y+cd.h+8 {
					members = append(members, oid)
					hasText = true
				}
			} else if otyp == "geo" {
				if locked, _ := other["lockedBackground"].(bool); locked {
					continue
				}
				if ow*oh >= cd.area*0.85 {
					continue
				}
				inside := ox >= cd.x-6 && oy >= cd.y-6 && ox+ow <= cd.x+cd.w+6 && oy+oh <= cd.y+cd.h+6
				leftStripe := ow <= 16 && math.Abs(ox-cd.x) <= 6 && math.Abs(oy-cd.y) <= 8 && math.Abs(oh-cd.h) <= 12
				topStripe := oh <= 16 && math.Abs(oy-cd.y) <= 6 && math.Abs(ox-cd.x) <= 8 && math.Abs(ow-cd.w) <= 12
				if inside || leftStripe || topStripe {
					members = append(members, oid)
				}
			}
		}
		if hasText && len(members) > 0 {
			allIDs := append([]string{cd.id}, members...)
			if autoFix {
				gid := "grp_auto_" + cd.id
				for _, mid := range allIDs {
					elems[mid]["groupId"] = gid
					claimed[mid] = true
				}
				fixedCount++
			} else {
				for _, mid := range allIDs {
					claimed[mid] = true
				}
				issues = append(issues, map[string]any{
					"code":     "ungrouped_compound_card",
					"shapeIds": allIDs,
					"message":  fmt.Sprintf("复合卡片 %s 及其内部 %d 个文字/装饰条未设置 groupId，拖拽时会散架", cd.id, len(members)),
				})
			}
		}
	}

	// Pass 3: Detect & auto-bind dangling arrow endpoints near card perimeters
	snapEndpointToBoxes := func(wx, wy float64, excludeShapeID string) (map[string]any, bool) {
		bestDist := 28.0
		var bestID string
		var bx, by, bw, bh float64
		for _, id := range ids {
			if id == excludeShapeID {
				continue
			}
			el := elems[id]
			typ := strings.ToLower(strVal(el, "type"))
			if typ != "geo" && typ != "note" {
				continue
			}
			if locked, _ := el["lockedBackground"].(bool); locked {
				continue
			}
			x, y, w, h := elemDims(el)
			if w < 40 || h < 28 || (w >= 640 && h <= 135) {
				continue
			}
			// Prefer largest box in the group (main card rect rather than 5px accent bar)
			if gid := strVal(el, "groupId"); gid != "" {
				isLargest := true
				for _, pid := range ids {
					if pid == id || strVal(elems[pid], "groupId") != gid {
						continue
					}
					pt := strings.ToLower(strVal(elems[pid], "type"))
					if pt == "geo" || pt == "note" {
						_, _, pw, ph := elemDims(elems[pid])
						if pw*ph > w*h {
							isLargest = false
							break
						}
					}
				}
				if !isLargest {
					continue
				}
			}
			dx := 0.0
			if wx < x {
				dx = x - wx
			} else if wx > x+w {
				dx = wx - (x + w)
			}
			dy := 0.0
			if wy < y {
				dy = y - wy
			} else if wy > y+h {
				dy = wy - (y + h)
			}
			d := math.Hypot(dx, dy)
			if d <= bestDist {
				bestDist = d
				bestID = id
				bx, by, bw, bh = x, y, w, h
			}
		}
		if bestID == "" {
			return nil, false
		}
		cx, cy := bx+bw*0.5, by+bh*0.5
		nx := (wx - cx) / math.Max(1, bw*0.5)
		ny := (wy - cy) / math.Max(1, bh*0.5)
		var side string
		var rawOff float64
		if math.Abs(nx) >= math.Abs(ny) {
			if nx >= 0 {
				side = "right"
			} else {
				side = "left"
			}
			rawOff = (wy - by) / math.Max(1, bh)
		} else {
			if ny >= 0 {
				side = "bottom"
			} else {
				side = "top"
			}
			rawOff = (wx - bx) / math.Max(1, bw)
		}
		off := math.Max(0.08, math.Min(0.92, rawOff))
		if math.Abs(off-0.5) <= 0.12 {
			off = 0.5
		} else {
			off = math.Round(off*100) / 100
		}
		anchor := []float64{0.5, 0.5}
		switch side {
		case "left":
			anchor = []float64{0, off}
		case "right":
			anchor = []float64{1, off}
		case "top":
			anchor = []float64{off, 0}
		case "bottom":
			anchor = []float64{off, 1}
		}
		return map[string]any{
			"shapeId": bestID,
			"anchor":  anchor,
			"side":    side,
			"offset":  off,
		}, true
	}

	for _, id := range ids {
		el := elems[id]
		if strings.ToLower(strVal(el, "type")) != "arrow" {
			continue
		}
		ax, ay := numVal(el, "x", 0), numVal(el, "y", 0)
		stMap, _ := el["start"].(map[string]any)
		enMap, _ := el["end"].(map[string]any)
		sx, sy := ax+numVal(stMap, "x", 0), ay+numVal(stMap, "y", 0)
		ex, ey := ax+numVal(enMap, "x", 0), ay+numVal(enMap, "y", 0)

		sbMap, hasSB := el["startBinding"].(map[string]any)
		ebMap, hasEB := el["endBinding"].(map[string]any)
		sbID := ""
		if hasSB {
			sbID = strVal(sbMap, "shapeId")
		}
		ebID := ""
		if hasEB {
			ebID = strVal(ebMap, "shapeId")
		}
		if sbID == "" || elems[sbID] == nil {
			if bind, ok := snapEndpointToBoxes(sx, sy, ebID); ok {
				if autoFix {
					el["startBinding"] = bind
					sbID = strVal(bind, "shapeId")
					fixedCount++
				} else {
					issues = append(issues, map[string]any{
						"code":     "dangling_arrow_start",
						"shapeIds": []string{id, strVal(bind, "shapeId")},
						"message":  fmt.Sprintf("箭头 %s 起点靠近卡片 %s 但未设置 startBinding", id, strVal(bind, "shapeId")),
					})
				}
			}
		}
		if ebID == "" || elems[ebID] == nil {
			if bind, ok := snapEndpointToBoxes(ex, ey, sbID); ok {
				if autoFix {
					el["endBinding"] = bind
					fixedCount++
				} else {
					issues = append(issues, map[string]any{
						"code":     "dangling_arrow_end",
						"shapeIds": []string{id, strVal(bind, "shapeId")},
						"message":  fmt.Sprintf("箭头 %s 终点靠近卡片 %s 但未设置 endBinding", id, strVal(bind, "shapeId")),
					})
				}
			}
		}
	}

	// Pass 4: Box overlap check (group-aware)
	type boxItem struct {
		id         string
		groupID    string
		x, y, w, h float64
	}
	var boxes []boxItem
	for _, id := range ids {
		el := elems[id]
		typ := strings.ToLower(strVal(el, "type"))
		if typ == "geo" || typ == "note" {
			locked, _ := el["lockedBackground"].(bool)
			x, y, w, h := elemDims(el)
			if locked || w < 24 || h < 24 {
				continue
			}
			boxes = append(boxes, boxItem{
				id:      id,
				groupID: strVal(el, "groupId"),
				x:       x,
				y:       y,
				w:       w,
				h:       h,
			})
		}
	}

	for i := 0; i < len(boxes); i++ {
		for j := i + 1; j < len(boxes); j++ {
			a := &boxes[i]
			b := &boxes[j]
			if a.groupID != "" && a.groupID == b.groupID {
				continue
			}
			ix := math.Min(a.x+a.w, b.x+b.w) - math.Max(a.x, b.x)
			iy := math.Min(a.y+a.h, b.y+b.h) - math.Max(a.y, b.y)
			if ix > 6 && iy > 6 {
				if autoFix {
					shift := iy + 32
					b.y += shift
					elems[b.id]["y"] = math.Round(b.y)
					if b.groupID != "" {
						for _, peer := range elems {
							if strVal(peer, "groupId") == b.groupID && strVal(peer, "id") != b.id {
								peer["y"] = math.Round(numVal(peer, "y", 0) + shift)
							}
						}
						for k := range boxes {
							if k != j && boxes[k].groupID == b.groupID {
								boxes[k].y += shift
							}
						}
					}
					fixedCount++
				} else {
					issues = append(issues, map[string]any{
						"code":     "overlapping_shapes",
						"shapeIds": []string{a.id, b.id},
						"message":  fmt.Sprintf("图元 %s 与 %s 存在重叠 (%.0fx%.0f px)", a.id, b.id, ix, iy),
					})
				}
			}
		}
	}

	if autoFix && fixedCount > 0 {
		ordered := make([]map[string]any, 0, len(elems))
		seen := map[string]bool{}
		for _, id := range order {
			if elems[id] != nil && !seen[id] {
				seen[id] = true
				ordered = append(ordered, elems[id])
			}
		}
		for _, id := range ids {
			if !seen[id] {
				ordered = append(ordered, elems[id])
			}
		}
		if _, err := saveDiskCanvasElements(absRoot, meta, ordered, false); err != nil {
			return nil, err
		}
	}

	return map[string]any{
		"ok":         len(issues) == 0,
		"issueCount": len(issues),
		"fixedCount": fixedCount,
		"issues":     issues,
	}, nil
}
