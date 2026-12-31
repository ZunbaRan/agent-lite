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

	// One tspan per line, each with a baseline of its own.
	text := func(lines []string, cx, cy, size, line float32, weight int, fill string) {
		fmt.Fprintf(&sb, `<text fill="%s" font-size="%.1f" font-weight="%d" text-anchor="middle">`, fill, size, weight)
		y := cy - float32(len(lines)-1)*line/2 + size*0.35
		for i, l := range lines {
			fmt.Fprintf(&sb, `<tspan x="%.1f" y="%.1f">%s</tspan>`, cx, y+float32(i)*line, html.EscapeString(l))
		}
		sb.WriteString(`</text>`)
	}
	if g.kind == "sequence" {
		for _, n := range g.nodes {
			cx := n.x + n.w*0.5
			fmt.Fprintf(&sb, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-dasharray="4 4" stroke-width="1.2"/>`, cx, n.y+n.h, cx, h-12, border)
		}
	}
	for _, e := range g.edges {
		if len(e.pts) < 2 {
			continue
		}
		var pts []string
		for _, p := range e.pts {
			pts = append(pts, fmt.Sprintf("%.1f,%.1f", p.x, p.y))
		}
		extra := ""
		if e.dashed {
			extra = ` stroke-dasharray="5 4"`
		}
		if !e.noHead {
			extra += ` marker-end="url(#arr)"`
		}
		fmt.Fprintf(&sb, `<polyline points="%s" fill="none" stroke="%s" stroke-width="1.5" stroke-linejoin="round"%s/>`, strings.Join(pts, " "), accent, extra)
	}
	for _, n := range g.nodes {
		if n.shape == mermaidDiamond {
			cx, cy := n.x+n.w/2, n.y+n.h/2
			fmt.Fprintf(&sb, `<polygon points="%.1f,%.1f %.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="%s" stroke="%s" stroke-width="1.3" stroke-linejoin="round"/>`,
				cx, n.y, n.x+n.w, cy, cx, n.y+n.h, n.x, cy, cardBg, border)
		} else {
			fmt.Fprintf(&sb, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" fill="%s" stroke="%s" stroke-width="1.3"/>`, n.x, n.y, n.w, n.h, n.radius(), cardBg, border)
		}
		text(n.lines, n.x+n.w/2, n.y+n.h/2, mermaidNodeFont, mermaidNodeLine, 500, fg)
	}
	// Labels last: their pills cover the lines that pass under them.
	for _, e := range g.edges {
		if len(e.lines) == 0 {
			continue
		}
		fmt.Fprintf(&sb, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" fill="%s" stroke="%s" stroke-width="0.8"/>`, e.lx, e.ly, e.lw, e.lh, min(9, e.lh/2), bg, border)
		text(e.lines, e.lx+e.lw/2, e.ly+e.lh/2, mermaidLabelFont, mermaidLabelLine, 400, muted)
	}
	sb.WriteString(`</svg>`)
	return sb.String()
}

func safeParseMermaidGraph(raw string) (g *mermaidGraph, ok bool) {
	defer func() {
		if recover() != nil {
			g, ok = nil, false
		}
	}()
	return parseMermaidGraph(raw)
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
			g, ok := safeParseMermaidGraph(raw)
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
				ui.Box().Style(style.Width(style.Fill), style.MaxHeight(420), style.Overflow(style.ScrollBoth)).Children(func() {
					ui.Box().Style(style.Width(w), style.Height(h), style.NoShrink(true)).DrawOver(func(p *ui.Painter, r ui.Rect) {
						defer func() { _ = recover() }()
						g.draw(p, r.X, r.Y, h, accent.Primary)
					})
				})
			})
		})
	}
}

// radius is the corner radius of a node that is not a diamond.
func (n *mermaidNode) radius() float32 {
	switch n.shape {
	case mermaidStadium:
		return n.h / 2
	case mermaidRounded:
		return min(16, n.h/2)
	}
	return 7
}

// draw paints the laid out diagram with its corner at (ox, oy).
func (g *mermaidGraph) draw(p *ui.Painter, ox, oy, h float32, line style.Color) {
	nodeFont := style.Of(style.FontSize(mermaidNodeFont), style.FontWeight(500))
	labelFont := style.Of(style.FontSize(mermaidLabelFont))
	text := func(lines []string, cx, cy, lineH float32, font style.Attr, col style.Color) {
		y := cy - float32(len(lines))*lineH/2
		for i, l := range lines {
			lay := p.ShapeText(l, font, 0)
			p.Text(lay, cx-lay.Width/2, y+float32(i)*lineH+(lineH-lay.Height)/2, col)
		}
	}
	if g.kind == "sequence" {
		for _, n := range g.nodes {
			cx := ox + n.x + n.w/2
			var life ui.Path
			life.MoveTo(cx, oy+n.y+n.h).LineTo(cx, oy+h-12).Dash(0, 4, 4).Cap(ui.ButtCap)
			p.StrokePath(&life, 1.2, theme.Outline)
		}
	}
	for i := range g.edges {
		drawMermaidEdge(p, &g.edges[i], ox, oy, line)
	}
	for i := range g.nodes {
		n := &g.nodes[i]
		cx, cy := ox+n.x+n.w/2, oy+n.y+n.h/2
		if n.shape == mermaidDiamond {
			var d ui.Path
			d.MoveTo(cx, oy+n.y).LineTo(ox+n.x+n.w, cy).LineTo(cx, oy+n.y+n.h).LineTo(ox+n.x, cy).Close()
			p.FillPath(&d, theme.SurfaceLowest)
			p.StrokePath(&d, 1.2, theme.Outline)
		} else {
			r := ui.Rect{X: ox + n.x, Y: oy + n.y, W: n.w, H: n.h}
			p.Fill(r, theme.SurfaceLowest, n.radius())
			p.Border(r, theme.Outline, 1.2, n.radius())
		}
		text(n.lines, cx, cy, mermaidNodeLine, nodeFont, theme.Ink)
	}
	// Labels last: their pills cover the lines that pass under them.
	for _, e := range g.edges {
		if len(e.lines) == 0 {
			continue
		}
		r := ui.Rect{X: ox + e.lx, Y: oy + e.ly, W: e.lw, H: e.lh}
		p.Fill(r, theme.CodeBlockBg, min(9, e.lh/2))
		p.Border(r, theme.CodeBlockEdge, 1, min(9, e.lh/2))
		text(e.lines, r.X+r.W/2, r.Y+r.H/2, mermaidLabelLine, labelFont, theme.Ink2)
	}
}

func drawMermaidEdge(p *ui.Painter, e *mermaidEdge, ox, oy float32, col style.Color) {
	if len(e.pts) < 2 {
		return
	}
	var path ui.Path
	for i, q := range e.pts {
		if i == 0 {
			path.MoveTo(ox+q.x, oy+q.y)
		} else {
			path.LineTo(ox+q.x, oy+q.y)
		}
	}
	if e.dashed {
		path.Dash(0, 5, 4).Cap(ui.ButtCap)
	}
	p.StrokePath(&path, 1.5, col)
	if e.noHead {
		return
	}
	a, b := e.pts[len(e.pts)-2], e.pts[len(e.pts)-1]
	ang := math.Atan2(float64(b.y-a.y), float64(b.x-a.x)) + math.Pi
	const head = 7.5
	tip := func(d float64) (x, y float32) {
		return ox + b.x + float32(head*math.Cos(ang+d)), oy + b.y + float32(head*math.Sin(ang+d))
	}
	x1, y1 := tip(-0.42)
	x2, y2 := tip(0.42)
	var arrow ui.Path
	arrow.MoveTo(ox+b.x, oy+b.y).LineTo(x1, y1).LineTo(x2, y2).Close()
	p.FillPath(&arrow, col)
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
