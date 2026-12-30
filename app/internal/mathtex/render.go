package mathtex

import (
	"container/list"
	"math"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// Draw renders the laid-out Box onto p with its left edge at x and its
// mathematical baseline at baselineY. Draw is panic-safe and idempotent.
func (b *Box) Draw(p *ui.Painter, x, baselineY float32, color style.Color) {
	if b == nil || p == nil {
		return
	}
	defer func() {
		_ = recover()
	}()

	c := resolvePaintColor(p, color)

	for _, op := range b.ops {
		switch op.kind {
		case opText:
			drawTextOp(p, x, baselineY, op, c)
		case opLine:
			dx := op.x1 - op.x0
			dy := op.y1 - op.y0
			if dx < 0 {
				dx = -dx
			}
			if dy < 0 {
				dy = -dy
			}
			if dx > 0.05 && dy > 0.05 {
				p.StrokePolyline([][2]float32{
					{x + op.x0, baselineY + op.y0},
					{x + op.x1, baselineY + op.y1},
				}, op.strokeW, c)
			} else {
				p.Line(x+op.x0, baselineY+op.y0, x+op.x1, baselineY+op.y1, op.strokeW, c)
			}
		case opPolyline:
			if len(op.pts) >= 2 {
				pts := make([][2]float32, len(op.pts))
				for i, pt := range op.pts {
					pts[i] = [2]float32{x + pt[0], baselineY + pt[1]}
				}
				p.StrokePolyline(pts, op.strokeW, c)
			}
		case opDelim:
			drawDelimiterOp(p, x+op.dx, baselineY+op.topY, baselineY+op.botY, op.width, op.strokeW, op.delim, c)
		case opCircle:
			var path ui.Path
			path.Circle(x+op.x0, baselineY+op.y0, op.r)
			p.FillPath(&path, c)
		case opTilde:
			drawTildeOp(p, x+op.dx, baselineY+op.dy, op.width, op.amp, op.strokeW, c)
		case opHBrace:
			drawHorizontalBrace(p, x+op.dx, baselineY+op.dy, op.width, op.amp, op.strokeW, op.over, c)
		}
	}
}

func resolvePaintColor(p *ui.Painter, c style.Color) style.Color {
	if th := p.Theme(); th != nil {
		if !c.IsSet() {
			return th.Resolve(th.Text)
		}
		return th.Resolve(c)
	}
	if !c.IsSet() {
		return style.RGB(24, 24, 28)
	}
	return c
}

func drawTextOp(p *ui.Painter, baseX, baselineY float32, op drawOp, c style.Color) {
	if op.text == "" {
		return
	}
	attrs := make([]style.Attr, 0, 4)
	attrs = append(attrs, style.FontSize(op.fontSize), style.NoWrap(true))
	if op.italic {
		attrs = append(attrs, style.Italic(true))
	}
	if op.bold {
		attrs = append(attrs, style.FontWeight(style.Bold))
	}
	if op.mono {
		mf := op.monoFont
		if mf == "" {
			mf = "Menlo"
		}
		attrs = append(attrs, style.Font(mf))
	}

	l := p.ShapeText(op.text, style.Of(attrs...), 0)
	if l == nil {
		return
	}

	drawX := baseX + op.dx
	if op.width > l.Width {
		drawX += (op.width - l.Width) * 0.5
	}

	var baseOffset float32
	if len(l.Lines) > 0 && l.Lines[0].Baseline > 0 {
		baseOffset = l.Lines[0].Baseline
	} else {
		baseOffset = 0.78 * op.fontSize
	}
	topY := baselineY + op.dy - baseOffset
	p.Text(l, drawX, topY, c)
}

func drawTildeOp(p *ui.Painter, x, midY, w, amp, strokeW float32, c style.Color) {
	var path ui.Path
	path.Cap(ui.RoundCap)
	path.MoveTo(x, midY+amp*0.5)
	path.CubeTo(
		x+w*0.30, midY-amp*1.4,
		x+w*0.70, midY+amp*1.4,
		x+w, midY-amp*0.5,
	)
	p.StrokePath(&path, strokeW, c)
}

func drawDelimiterOp(p *ui.Painter, x, topY, botY, w, strokeW float32, delim string, c style.Color) {
	if delim == "" || delim == "." || botY <= topY {
		return
	}
	h := botY - topY
	midY := (topY + botY) * 0.5
	padX := w * 0.16

	switch delim {
	case "(":
		var path ui.Path
		path.Cap(ui.RoundCap)
		rightX := x + w - padX
		curveX := x + padX*0.5
		path.MoveTo(rightX, topY)
		path.CubeTo(curveX, topY+h*0.24, curveX, botY-h*0.24, rightX, botY)
		p.StrokePath(&path, strokeW, c)
	case ")":
		var path ui.Path
		path.Cap(ui.RoundCap)
		leftX := x + padX
		curveX := x + w - padX*0.5
		path.MoveTo(leftX, topY)
		path.CubeTo(curveX, topY+h*0.24, curveX, botY-h*0.24, leftX, botY)
		p.StrokePath(&path, strokeW, c)
	case "[":
		x0 := x + padX + strokeW*0.5
		x1 := x + w - padX*0.6
		p.StrokePolyline([][2]float32{
			{x1, topY},
			{x0, topY},
			{x0, botY},
			{x1, botY},
		}, strokeW, c)
	case "]":
		x0 := x + padX*0.6
		x1 := x + w - padX - strokeW*0.5
		p.StrokePolyline([][2]float32{
			{x0, topY},
			{x1, topY},
			{x1, botY},
			{x0, botY},
		}, strokeW, c)
	case "⌊":
		x0 := x + padX + strokeW*0.5
		x1 := x + w - padX*0.6
		p.StrokePolyline([][2]float32{
			{x0, topY},
			{x0, botY},
			{x1, botY},
		}, strokeW, c)
	case "⌋":
		x0 := x + padX*0.6
		x1 := x + w - padX - strokeW*0.5
		p.StrokePolyline([][2]float32{
			{x1, topY},
			{x1, botY},
			{x0, botY},
		}, strokeW, c)
	case "⌈":
		x0 := x + padX + strokeW*0.5
		x1 := x + w - padX*0.6
		p.StrokePolyline([][2]float32{
			{x1, topY},
			{x0, topY},
			{x0, botY},
		}, strokeW, c)
	case "⌉":
		x0 := x + padX*0.6
		x1 := x + w - padX - strokeW*0.5
		p.StrokePolyline([][2]float32{
			{x0, topY},
			{x1, topY},
			{x1, botY},
		}, strokeW, c)
	case "{":
		drawCurlyBrace(p, x, topY, botY, w, strokeW, true, c)
	case "}":
		drawCurlyBrace(p, x, topY, botY, w, strokeW, false, c)
	case "|":
		cx := x + w*0.5
		p.Line(cx, topY, cx, botY, strokeW, c)
	case "‖":
		gap := max32(w*0.36, 2.2)
		cx := x + w*0.5
		p.Line(cx-gap*0.5, topY, cx-gap*0.5, botY, strokeW, c)
		p.Line(cx+gap*0.5, topY, cx+gap*0.5, botY, strokeW, c)
	case "⟨":
		p.StrokePolyline([][2]float32{
			{x + w - padX, topY},
			{x + padX, midY},
			{x + w - padX, botY},
		}, strokeW, c)
	case "⟩":
		p.StrokePolyline([][2]float32{
			{x + padX, topY},
			{x + w - padX, midY},
			{x + padX, botY},
		}, strokeW, c)
	case "/":
		p.StrokePolyline([][2]float32{
			{x + w - padX, topY},
			{x + padX, botY},
		}, strokeW, c)
	case `\`:
		p.StrokePolyline([][2]float32{
			{x + padX, topY},
			{x + w - padX, botY},
		}, strokeW, c)
	default:
		drawTextOp(p, x, midY+0.25*w, drawOp{
			kind:     opText,
			text:     delim,
			width:    w,
			fontSize: max32(w*1.6, 12),
		}, c)
	}
}

func drawCurlyBrace(p *ui.Painter, x, topY, botY, w, strokeW float32, left bool, c style.Color) {
	h := botY - topY
	midY := (topY + botY) * 0.5
	r := min32(w*0.36, h*0.16)

	var tipX, stemX, beakX float32
	if left {
		tipX = x + w*0.86
		stemX = x + w*0.50
		beakX = x + w*0.14
	} else {
		tipX = x + w*0.14
		stemX = x + w*0.50
		beakX = x + w*0.86
	}

	var path ui.Path
	path.Cap(ui.RoundCap)
	path.Join(ui.RoundJoin)
	path.MoveTo(tipX, topY)
	path.QuadTo(stemX, topY, stemX, topY+r)
	path.LineTo(stemX, midY-r)
	path.QuadTo(stemX, midY, beakX, midY)
	path.QuadTo(stemX, midY, stemX, midY+r)
	path.LineTo(stemX, botY-r)
	path.QuadTo(stemX, botY, tipX, botY)
	p.StrokePath(&path, strokeW, c)
}

// drawHorizontalBrace draws a curly brace lying on its side in the box (x, topY, w, h).
func drawHorizontalBrace(p *ui.Painter, x, topY, w, h, strokeW float32, over bool, c style.Color) {
	x0 := x + strokeW*0.5
	x1 := x + w - strokeW*0.5
	cx := x + w*0.5
	midY := topY + h*0.5
	r := min32(h*0.7, (x1-x0)*0.25)

	// The two tips point at the base; the beak points at the label.
	tipY, beakY := topY, topY+h
	if over {
		tipY, beakY = beakY, tipY
	}

	var path ui.Path
	path.Cap(ui.RoundCap)
	path.Join(ui.RoundJoin)
	path.MoveTo(x0, tipY)
	path.QuadTo(x0, midY, x0+r, midY)
	path.LineTo(cx-r, midY)
	path.QuadTo(cx, midY, cx, beakY)
	path.QuadTo(cx, midY, cx+r, midY)
	path.LineTo(x1-r, midY)
	path.QuadTo(x1, midY, x1, tipY)
	p.StrokePath(&path, strokeW, c)
}

// --- Bounded LRU Cache for InlineMath & BlockElement ---

const maxInlineCacheEntries = 512

type inlineCacheKey struct {
	tex      string
	sizeBits uint32
	dark     bool
}

type inlineCacheEntry struct {
	key inlineCacheKey
	box *Box
}

type boxLRU struct {
	mu    sync.Mutex
	max   int
	order *list.List
	items map[inlineCacheKey]*list.Element
}

func newBoxLRU(capacity int) *boxLRU {
	return &boxLRU{
		max:   capacity,
		order: list.New(),
		items: make(map[inlineCacheKey]*list.Element, capacity),
	}
}

func (c *boxLRU) get(k inlineCacheKey) (*Box, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[k]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(inlineCacheEntry).box, true
}

func (c *boxLRU) put(k inlineCacheKey, b *Box) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[k]; ok {
		el.Value = inlineCacheEntry{key: k, box: b}
		c.order.MoveToFront(el)
		return
	}
	el := c.order.PushFront(inlineCacheEntry{key: k, box: b})
	c.items[k] = el
	for c.order.Len() > c.max {
		back := c.order.Back()
		if back == nil {
			break
		}
		ev := back.Value.(inlineCacheEntry)
		delete(c.items, ev.key)
		c.order.Remove(back)
	}
}

var (
	globalInlineCache  = newBoxLRU(maxInlineCacheEntries)
	globalDisplayCache = newBoxLRU(256)
)

func detectDarkFromColorFn(colorFn func() style.Color) (c style.Color, dark bool) {
	if colorFn == nil {
		return style.Color{}, false
	}
	defer func() {
		_ = recover()
	}()
	c = colorFn()
	if !c.IsSet() || c.Themed() {
		return c, false
	}
	srgb := c.SRGB()
	// Light foreground ink (high luminance) corresponds to a dark theme background.
	lum := 0.299*float32(srgb.R) + 0.587*float32(srgb.G) + 0.114*float32(srgb.B)
	return c, lum >= 128
}

// InlineObject builds a cached MyGo markdown.InlineObject for inline TeX math ($...$).
// It uses a bounded thread-safe LRU cache keyed by (tex, fontSize, dark) so repeated
// invocations while paragraphs stream in avoid redundant parsing and layout.
func InlineObject(tex string, fontSize float32, colorFn func() style.Color) (markdown.InlineObject, bool) {
	if strings.TrimSpace(tex) == "" {
		return markdown.InlineObject{}, false
	}
	if fontSize <= 0 {
		fontSize = 15
	}
	// Quantize fontSize to 0.05 DIP to keep float cache keys stable.
	qSize := float32(math.Round(float64(fontSize)*20.0) / 20.0)
	initColor, dark := detectDarkFromColorFn(colorFn)
	key := inlineCacheKey{
		tex:      tex,
		sizeBits: math.Float32bits(qSize),
		dark:     dark,
	}

	box, ok := globalInlineCache.get(key)
	if !ok {
		box = Layout(tex, Style{
			FontSize: qSize,
			Color:    initColor,
			Display:  false,
		})
		globalInlineCache.put(key, box)
	}
	if box == nil || box.Width <= 0 {
		return markdown.InlineObject{}, false
	}

	return markdown.InlineObject{
		Width:  box.Width,
		Height: box.Height,
		Depth:  box.Depth,
		Draw: func(p *ui.Painter, r ui.Rect) {
			defer func() {
				_ = recover()
			}()
			var col style.Color
			if colorFn != nil {
				col, _ = detectDarkFromColorFn(colorFn)
			}
			box.Draw(p, r.X, r.Y+box.Height, col)
		},
	}, true
}

// BlockElement creates a centered, padded MyGo ui.Element for display math ($$...$$).
// Its Draw callback is protected by a recover guard, and if onClick is non-nil,
// clicking or activating the formula triggers onClick(tex) so Readex can open a follow-up card.
func BlockElement(tex string, fontSize float32, color style.Color, onClick func(tex string)) ui.Element {
	if fontSize <= 0 {
		fontSize = 17
	}
	qSize := float32(math.Round(float64(fontSize)*20.0) / 20.0)
	srgb := color.SRGB()
	dark := color.IsSet() && !color.Themed() && (0.299*float32(srgb.R)+0.587*float32(srgb.G)+0.114*float32(srgb.B) >= 128)
	key := inlineCacheKey{
		tex:      tex,
		sizeBits: math.Float32bits(qSize),
		dark:     dark,
	}

	box, ok := globalDisplayCache.get(key)
	if !ok {
		box = Layout(tex, Style{
			FontSize: qSize,
			Color:    color,
			Display:  true,
		})
		globalDisplayCache.put(key, box)
	}

	const (
		padX = float32(14)
		padY = float32(10)
	)

	attrs := []style.Attr{
		style.Width(style.Fill),
		style.Radius(8),
	}
	if onClick != nil {
		attrs = append(attrs,
			style.Cursor(style.CursorPointer),
			style.Hover(style.Background(style.Palette.SurfaceHover)),
		)
	}

	el := ui.Box().
		Style(attrs...).
		Measure(func(maxW, maxH float32) (w, h float32) {
			return box.Width + 2*padX, box.TotalHeight() + 2*padY
		}).
		Draw(func(p *ui.Painter, r ui.Rect) {
			safeDrawBlock(p, r, box, color, padX)
		})

	if onClick != nil {
		captured := tex
		el = el.Focusable().OnClick(func() {
			onClick(captured)
		})
	}
	return el
}

func safeDrawBlock(p *ui.Painter, r ui.Rect, box *Box, color style.Color, padX float32) {
	defer func() {
		_ = recover()
	}()
	if p == nil || box == nil {
		return
	}
	drawX := r.X + (r.W-box.Width)*0.5
	if drawX < r.X+padX*0.5 {
		drawX = r.X + padX*0.5
	}
	baselineY := r.Y + (r.H-box.TotalHeight())*0.5 + box.Height
	box.Draw(p, drawX, baselineY, color)
}
