package shell

import (
	"fmt"
	"html"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/artifact"
	"agentlite/internal/theme"
)

// mermaidGraph holds a lightweight parsed representation of common Mermaid
// diagrams (flowchart / graph TD/LR, stateDiagram, sequenceDiagram) for instant
// zero-WebView native rendering inside chat + SVG export for box/pen annotation.
type mermaidGraph struct {
	kind      string // "flow" | "sequence"
	direction string // "TD" | "LR"
	nodes     []mermaidNode
	nodeIdx   map[string]int
	edges     []mermaidEdge
}

type mermaidNode struct {
	id    string
	label string
	col   int
	row   int
	x, y  float32
	w, h  float32
}

type mermaidEdge struct {
	from  string
	to    string
	label string
	dashed bool
}

func parseMermaidGraph(raw string) (*mermaidGraph, bool) {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) == 0 {
		return nil, false
	}
	g := &mermaidGraph{kind: "flow", direction: "TD", nodeIdx: map[string]int{}}
	headerSeen := false

	ensureNode := func(id, lbl string) string {
		id = strings.TrimSpace(id)
		if id == "" {
			return ""
		}
		if lbl == "" {
			lbl = id
		}
		if idx, ok := g.nodeIdx[id]; ok {
			if lbl != id && g.nodes[idx].label == id {
				g.nodes[idx].label = lbl
			}
			return id
		}
		g.nodeIdx[id] = len(g.nodes)
		g.nodes = append(g.nodes, mermaidNode{id: id, label: lbl})
		return id
	}

	parseNodeToken := func(tok string) (id, label string) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return "", ""
		}
		for _, pair := range [][2]string{{"[\"", "\"]"}, {"(\"", "\")"}, {"[\"", "]"}, {"[", "]"}, {"(", ")"}, {"{", "}"}} {
			openIdx := strings.Index(tok, pair[0])
			if openIdx > 0 && strings.HasSuffix(tok, pair[1]) {
				id = strings.TrimSpace(tok[:openIdx])
				label = strings.Trim(tok[openIdx+len(pair[0]):len(tok)-len(pair[1])], `" `)
				return id, label
			}
		}
		return strings.Trim(tok, `" `), strings.Trim(tok, `" `)
	}

	for _, line := range lines {
		l := strings.TrimSpace(line)
		if l == "" || strings.HasPrefix(l, "%%") {
			continue
		}
		lower := strings.ToLower(l)
		if !headerSeen {
			headerSeen = true
			switch {
			case strings.HasPrefix(lower, "flowchart "), strings.HasPrefix(lower, "graph "):
				parts := strings.Fields(l)
				if len(parts) >= 2 {
					dir := strings.ToUpper(parts[1])
					if dir == "LR" || dir == "RL" {
						g.direction = "LR"
					}
				}
				continue
			case strings.HasPrefix(lower, "sequencediagram"):
				g.kind = "sequence"
				g.direction = "LR"
				continue
			case strings.HasPrefix(lower, "statediagram"):
				g.kind = "flow"
				g.direction = "TD"
				continue
			default:
				return nil, false
			}
		}
		if strings.HasPrefix(lower, "subgraph ") || lower == "end" || strings.HasPrefix(lower, "classdef ") || strings.HasPrefix(lower, "style ") {
			continue
		}

		if g.kind == "sequence" {
			if strings.HasPrefix(lower, "participant ") || strings.HasPrefix(lower, "actor ") {
				rest := strings.TrimSpace(l[strings.IndexByte(l, ' ')+1:])
				if asIdx := strings.Index(strings.ToLower(rest), " as "); asIdx > 0 {
					ensureNode(rest[:asIdx], rest[asIdx+4:])
				} else {
					ensureNode(rest, rest)
				}
				continue
			}
			for _, sep := range []string{"-->>", "->>", "-->", "->"} {
				if idx := strings.Index(l, sep); idx > 0 {
					left := strings.TrimSpace(l[:idx])
					right := strings.TrimSpace(l[idx+len(sep):])
					msg := ""
					if cIdx := strings.IndexByte(right, ':'); cIdx > 0 {
						msg = strings.TrimSpace(right[cIdx+1:])
						right = strings.TrimSpace(right[:cIdx])
					}
					a := ensureNode(left, left)
					b := ensureNode(right, right)
					if a != "" && b != "" {
						g.edges = append(g.edges, mermaidEdge{from: a, to: b, label: msg, dashed: strings.HasPrefix(sep, "--")})
					}
					break
				}
			}
			continue
		}

		// Flowchart / State edges: A -->|lbl| B or A -- lbl --> B or A --> B
		matchedEdge := false
		for _, arrow := range []string{"-.->", "==>", "-->", "---"} {
			if idx := strings.Index(l, arrow); idx > 0 {
				leftRaw := strings.TrimSpace(l[:idx])
				rightRaw := strings.TrimSpace(l[idx+len(arrow):])
				edgeLbl := ""
				if strings.HasPrefix(rightRaw, "|") {
					if endBar := strings.IndexByte(rightRaw[1:], '|'); endBar >= 0 {
						edgeLbl = strings.TrimSpace(rightRaw[1 : 1+endBar])
						rightRaw = strings.TrimSpace(rightRaw[2+endBar:])
					}
				} else if midDash := strings.Index(leftRaw, "-- "); midDash > 0 {
					edgeLbl = strings.TrimSpace(leftRaw[midDash+3:])
					leftRaw = strings.TrimSpace(leftRaw[:midDash])
				}
				idA, lblA := parseNodeToken(leftRaw)
				idB, lblB := parseNodeToken(rightRaw)
				if idA != "" && idB != "" {
					ensureNode(idA, lblA)
					ensureNode(idB, lblB)
					g.edges = append(g.edges, mermaidEdge{from: idA, to: idB, label: edgeLbl, dashed: arrow == "-.->"})
					matchedEdge = true
				}
				break
			}
		}
		if !matchedEdge {
			id, lbl := parseNodeToken(l)
			if id != "" && !strings.ContainsAny(id, " ;:") {
				ensureNode(id, lbl)
			}
		}
	}

	if len(g.nodes) == 0 || len(g.nodes) > 36 {
		return nil, false
	}
	layoutMermaidGraph(g)
	return g, true
}

func layoutMermaidGraph(g *mermaidGraph) {
	if g.kind == "sequence" {
		for i := range g.nodes {
			n := &g.nodes[i]
			n.w = max(96, min(180, float32(monoStringCols(n.label))*8+28))
			n.h = 34
			n.x = 24 + float32(i)*164
			n.y = 20
		}
		return
	}

	// Assign ranks via relaxed BFS from roots.
	inDeg := make([]int, len(g.nodes))
	adj := make([][]int, len(g.nodes))
	for _, e := range g.edges {
		u, okU := g.nodeIdx[e.from]
		v, okV := g.nodeIdx[e.to]
		if okU && okV && u != v {
			adj[u] = append(adj[u], v)
			inDeg[v]++
		}
	}
	rank := make([]int, len(g.nodes))
	visited := make([]bool, len(g.nodes))
	var queue []int
	for i := range g.nodes {
		if inDeg[i] == 0 {
			queue = append(queue, i)
			visited[i] = true
		}
	}
	if len(queue) == 0 {
		queue = append(queue, 0)
		visited[0] = true
	}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, v := range adj[u] {
			if rank[u]+1 > rank[v] && rank[u]+1 < len(g.nodes) {
				rank[v] = rank[u] + 1
			}
			if !visited[v] {
				visited[v] = true
				queue = append(queue, v)
			}
		}
	}
	layers := map[int][]int{}
	maxRank := 0
	for i := range g.nodes {
		r := rank[i]
		layers[r] = append(layers[r], i)
		if r > maxRank {
			maxRank = r
		}
	}
	for r := 0; r <= maxRank; r++ {
		rowNodes := layers[r]
		for pos, idx := range rowNodes {
			n := &g.nodes[idx]
			n.w = max(96, min(210, float32(monoStringCols(n.label))*7.8+28))
			n.h = 36
			if g.direction == "LR" {
				n.x = 24 + float32(r)*196
				n.y = 22 + float32(pos)*62
			} else {
				n.x = 24 + float32(pos)*186
				n.y = 22 + float32(r)*72
			}
		}
	}
}

func (g *mermaidGraph) bounds() (w, h float32) {
	w, h = 260, 120
	if g.kind == "sequence" {
		for _, n := range g.nodes {
			if n.x+n.w+28 > w {
				w = n.x + n.w + 28
			}
		}
		h = 84 + float32(len(g.edges))*44
		return w, h
	}
	for _, n := range g.nodes {
		if n.x+n.w+28 > w {
			w = n.x + n.w + 28
		}
		if n.y+n.h+26 > h {
			h = n.y + n.h + 26
		}
	}
	return w, h
}

// buildMermaidSVG generates a clean standalone themed SVG document so opening
// the diagram in Right Preview / Floating Card supports Zoom + Box/Pen visual
// annotation (`webAnnotations`) + CapturePage() out of the box!
func buildMermaidSVG(g *mermaidGraph, dark bool) string {
	w, h := g.bounds()
	bg, cardBg, border, fg, muted, accent := "#F8F9FC", "#FFFFFF", "#CBD2E1", "#1A1C21", "#6B6E77", "#435B8C"
	if dark {
		bg, cardBg, border, fg, muted, accent = "#222226", "#2A2A2F", "#454854", "#E2E2E7", "#96969F", "#96B5EE"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" width="%.0f" height="%.0f" style="background:%s;font-family:-apple-system,BlinkMacSystemFont,'Inter','PingFang SC',sans-serif;">`, w, h, w, h, bg)
	fmt.Fprintf(&sb, `<defs><marker id="arr" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse"><path d="M 0 1.5 L 10 5 L 0 8.5 z" fill="%s"/></marker></defs>`, accent)

	if g.kind == "sequence" {
		for _, n := range g.nodes {
			cx := n.x + n.w*0.5
			fmt.Fprintf(&sb, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-dasharray="4 4" stroke-width="1.2"/>`, cx, n.y+n.h, cx, h-16, border)
			fmt.Fprintf(&sb, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="8" fill="%s" stroke="%s" stroke-width="1.3"/>`, n.x, n.y, n.w, n.h, cardBg, border)
			fmt.Fprintf(&sb, `<text x="%.1f" y="%.1f" fill="%s" font-size="12.5" font-weight="600" text-anchor="middle" dominant-baseline="central">%s</text>`, cx, n.y+n.h*0.5, fg, html.EscapeString(n.label))
		}
		for i, e := range g.edges {
			u, v := g.nodes[g.nodeIdx[e.from]], g.nodes[g.nodeIdx[e.to]]
			y := 80 + float32(i)*42
			x1, x2 := u.x+u.w*0.5, v.x+v.w*0.5
			dash := ""
			if e.dashed {
				dash = ` stroke-dasharray="5 4"`
			}
			fmt.Fprintf(&sb, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="1.5"%s marker-end="url(#arr)"/>`, x1, y, x2, y, accent, dash)
			if e.label != "" {
				fmt.Fprintf(&sb, `<text x="%.1f" y="%.1f" fill="%s" font-size="11" text-anchor="middle">%s</text>`, (x1+x2)*0.5, y-6, muted, html.EscapeString(e.label))
			}
		}
	} else {
		for _, e := range g.edges {
			uIdx, okU := g.nodeIdx[e.from]
			vIdx, okV := g.nodeIdx[e.to]
			if !okU || !okV {
				continue
			}
			u, v := g.nodes[uIdx], g.nodes[vIdx]
			var x1, y1, x2, y2 float32
			if g.direction == "LR" {
				x1, y1 = u.x+u.w, u.y+u.h*0.5
				x2, y2 = v.x, v.y+v.h*0.5
			} else {
				x1, y1 = u.x+u.w*0.5, u.y+u.h
				x2, y2 = v.x+v.w*0.5, v.y
			}
			dash := ""
			if e.dashed {
				dash = ` stroke-dasharray="5 4"`
			}
			fmt.Fprintf(&sb, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="1.5"%s marker-end="url(#arr)"/>`, x1, y1, x2, y2, accent, dash)
			if e.label != "" {
				fmt.Fprintf(&sb, `<text x="%.1f" y="%.1f" fill="%s" font-size="11" text-anchor="middle">%s</text>`, (x1+x2)*0.5, (y1+y2)*0.5-4, muted, html.EscapeString(e.label))
			}
		}
		for _, n := range g.nodes {
			fmt.Fprintf(&sb, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="9" fill="%s" stroke="%s" stroke-width="1.3"/>`, n.x, n.y, n.w, n.h, cardBg, border)
			fmt.Fprintf(&sb, `<text x="%.1f" y="%.1f" fill="%s" font-size="12.5" font-weight="500" text-anchor="middle" dominant-baseline="central">%s</text>`, n.x+n.w*0.5, n.y+n.h*0.5, fg, html.EscapeString(n.label))
		}
	}
	sb.WriteString(`</svg>`)
	return sb.String()
}

// configureMarkdownMermaid hooks native pure-Go Metal Mermaid diagram rendering
// into Markdown code blocks (` ```mermaid `) with zero inline WebView scroll jank,
// plus a 1-click "圈画批注" action that opens the diagram in the Artifact Preview
// Dock with Box/Pen visual annotation ready.
func (s *Shell) configureMarkdownMermaid(opts *markdown.Options) {
	if opts == nil {
		return
	}
	if opts.Code == nil {
		opts.Code = map[string]func(*markdown.CodeBlockView){}
	}
	opts.Code["mermaid"] = func(b *markdown.CodeBlockView) {
		showSource := ui.NewSignal(false)
		ui.Dynamic(func() {
			raw := b.Code()
			streaming := b.Open()
			if showSource.Get() || streaming {
				ui.Column().Style(
					style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(6),
					style.Background(theme.CodeBlockBg), style.BorderWidth(1), style.BorderColor(theme.CodeBlockEdge),
				).Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
						ui.Text("Mermaid").Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1))
						if !streaming {
							mini("mer-view", s.tr("预览图表", "Diagram")).OnClick(func() { showSource.Set(false) })
						}
					})
					b.Body()
				})
				return
			}
			g, ok := parseMermaidGraph(raw)
			if !ok {
				ui.Column().Style(
					style.Width(style.Fill), style.Padding(10, 12), style.Radius(10),
					style.Background(theme.CodeBlockBg), style.BorderWidth(1), style.BorderColor(theme.CodeBlockEdge),
				).Children(func() { b.Body() })
				return
			}

			w, h := g.bounds()
			accent := s.consoleAccent()
			ui.Column().Style(
				style.Width(style.Fill), style.Radius(12), style.Overflow(style.Clip),
				style.Background(theme.CodeBlockBg), style.BorderWidth(1), style.BorderColor(theme.CodeBlockEdge),
			).Children(func() {
				// Subtle contextual toolbar header (diagram label + 1-click Annotate & Source toggle)
				ui.Row().Style(
					style.Width(style.Fill), style.Height(30), style.Padding(0, 10), style.Gap(6),
					style.Align(style.Center), style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.CodeBlockEdge),
				).Children(func() {
					ui.Icon(lucide.GitFork()).Style(style.FontSize(12), style.TextColor(theme.Ink3))
					ui.Text(s.tr("流程图", "Diagram")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.Grow(1))
					mini("mer-ann", s.tr("圈画批注", "Annotate")).OnClick(func() {
						s.openMermaidForAnnotation(g, raw)
					})
					mini("mer-src", s.tr("源码", "Code")).OnClick(func() { showSource.Set(true) })
				})

				// Pure-Go native MyGo canvas drawing (120fps Metal, zero inline WebView!).
				ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(400)).Children(func() {
					font := style.Of(style.FontSize(12), style.FontWeight(500))
					lblFont := style.Of(style.FontSize(10.5))
					ui.Box().Style(style.Width(w), style.Height(h)).DrawOver(func(p *ui.Painter, r ui.Rect) {
						ox, oy := r.X, r.Y
						if g.kind == "sequence" {
							for _, n := range g.nodes {
								cx := ox + n.x + n.w*0.5
								p.Line(cx, oy+n.y+n.h, cx, oy+h-16, 1.2, theme.CodeBlockEdge)
								nr := ui.Rect{X: ox + n.x, Y: oy + n.y, W: n.w, H: n.h}
								p.Fill(nr, theme.SurfaceLowest, 8)
								p.Border(nr, theme.Outline, 1.2, 8)
								lay := p.ShapeText(n.label, font, n.w-12)
								p.Text(lay, nr.X+(nr.W-lay.Width)*0.5, nr.Y+(nr.H-lay.Height)*0.5, theme.Ink)
							}
							for idx, e := range g.edges {
								u, v := g.nodes[g.nodeIdx[e.from]], g.nodes[g.nodeIdx[e.to]]
								y := oy + 80 + float32(idx)*42
								x1, x2 := ox+u.x+u.w*0.5, ox+v.x+v.w*0.5
								drawMermaidArrow(p, x1, y, x2, y, accent.Primary)
								if e.label != "" {
									lay := p.ShapeText(e.label, lblFont, 160)
									p.Text(lay, (x1+x2)*0.5-lay.Width*0.5, y-lay.Height-3, theme.Ink2)
								}
							}
							return
						}
						for _, e := range g.edges {
							uIdx, okU := g.nodeIdx[e.from]
							vIdx, okV := g.nodeIdx[e.to]
							if !okU || !okV {
								continue
							}
							u, v := g.nodes[uIdx], g.nodes[vIdx]
							var x1, y1, x2, y2 float32
							if g.direction == "LR" {
								x1, y1 = ox+u.x+u.w, oy+u.y+u.h*0.5
								x2, y2 = ox+v.x, oy+v.y+v.h*0.5
							} else {
								x1, y1 = ox+u.x+u.w*0.5, oy+u.y+u.h
								x2, y2 = ox+v.x+v.w*0.5, oy+v.y
							}
							drawMermaidArrow(p, x1, y1, x2, y2, accent.Primary)
							if e.label != "" {
								lay := p.ShapeText(e.label, lblFont, 150)
								p.Text(lay, (x1+x2)*0.5-lay.Width*0.5, (y1+y2)*0.5-lay.Height-2, theme.Ink2)
							}
						}
						for _, n := range g.nodes {
							nr := ui.Rect{X: ox + n.x, Y: oy + n.y, W: n.w, H: n.h}
							p.Fill(nr, theme.SurfaceLowest, 9)
							p.Border(nr, theme.Outline, 1.2, 9)
							lay := p.ShapeText(n.label, font, n.w-14)
							p.Text(lay, nr.X+(nr.W-lay.Width)*0.5, nr.Y+(nr.H-lay.Height)*0.5, theme.Ink)
						}
					})
				})
			})
		})
	}
}

func drawMermaidArrow(p *ui.Painter, x1, y1, x2, y2 float32, col style.Color) {
	p.Line(x1, y1, x2, y2, 1.5, col)
	ang := math.Atan2(float64(y2-y1), float64(x2-x1))
	const head = 6.5
	a1 := ang + math.Pi - 0.45
	a2 := ang + math.Pi + 0.45
	p.Line(x2, y2, x2+float32(head*math.Cos(a1)), y2+float32(head*math.Sin(a1)), 1.5, col)
	p.Line(x2, y2, x2+float32(head*math.Cos(a2)), y2+float32(head*math.Sin(a2)), 1.5, col)
}

func (s *Shell) openMermaidForAnnotation(g *mermaidGraph, rawMermaid string) {
	if s.artifactSvc == nil {
		return
	}
	svg := buildMermaidSVG(g, theme.IsDark())
	rec, err := s.artifactSvc.Create(artifact.CreateInput{
		SessionID: s.activeSessID(),
		Kind:      "svg",
		Title:     s.tr("Mermaid 流程图", "Mermaid Diagram"),
		Note:      truncateRunes(strings.TrimSpace(rawMermaid), 100, "…"),
		MIME:      "image/svg+xml",
		Content:   []byte(svg),
		Author:    "agent",
	})
	if err != nil {
		s.consoleToast(err.Error())
		return
	}
	_ = s.artifacts().Open(OpenArtifactIntent{
		ArtifactID: rec.ID,
		Mode:       "preview",
		Origin:     "mermaid-annotate",
	})
}
