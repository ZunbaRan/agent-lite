package shell

import (
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"

	"agentlite/internal/theme"
)

// Amp-style Hand-Sketched Response Highlighter + Dynamic Curved Pointer Arrow.
//
// When the latest completed assistant message asks the user to make a decision,
// confirm a path, or perform a manual action (even buried several paragraphs up),
// Agent Lite:
//   1. Highlights that exact verbatim sentence with a 2-pass translucent organic
//      chisel-tip marker brush underneath native selectable RichText glyphs
//      (slightly angled nib caps, gentle hand-drawn edge wobble, subtle bottom
//      ink pooling, smooth 230ms left-to-right marker swipe-in, zero mutation of
//      m.text, and live window-DIP coordinate capture).
//   2. Draws an organic hand-drawn Cubic Bézier green arrow that dynamically
//      bridges from the horizontal position of the highlighted sentence down
//      into the recommended "(↑)" suggested reply pill (120fps Path.Trim draw-in,
//      0 idle CPU once settled).

func highlighterMarkColor() style.Color {
	if theme.IsDark() {
		return style.RGBA(58, 174, 102, 0.30)
	}
	return style.RGBA(154, 236, 174, 0.48)
}

func markerWashPrimaryColor() style.Color {
	if theme.IsDark() {
		return style.RGBA(56, 184, 104, 0.27)
	}
	return style.RGBA(152, 236, 172, 0.47)
}

func markerWashCoreColor() style.Color {
	if theme.IsDark() {
		return style.RGBA(78, 210, 126, 0.17)
	}
	return style.RGBA(124, 224, 150, 0.27)
}

func markerBottomEdgeInkColor() style.Color {
	if theme.IsDark() {
		return style.RGBA(112, 232, 148, 0.21)
	}
	return style.RGBA(72, 186, 106, 0.25)
}

func calloutArrowColor() style.Color {
	if theme.IsDark() {
		return style.Hex("#7FE096")
	}
	return style.Hex("#3BA55D")
}

// latestCompletedAgentMsgID returns the message ID of the final completed,
// non-provisional assistant reply in the active chat (or 0 if none / running).
func (s *Shell) latestCompletedAgentMsgID() int {
	if s.chat.running {
		return 0
	}
	for i := len(s.chat.msgs) - 1; i >= 0; i-- {
		m := s.chat.msgs[i]
		if m == nil {
			continue
		}
		if m.role == roleUser {
			// User sent a newer message with no completed reply yet.
			return 0
		}
		if m.role == roleAgent && m.done && !m.provisional && strings.TrimSpace(m.text) != "" {
			return m.id
		}
	}
	return 0
}

// activeHighlightQuote returns the verbatim sentence to highlight in the latest
// completed assistant message, or "" when no decision/action needs attention.
func (s *Shell) activeHighlightQuote(agentText string) string {
	if !s.settings.get().smartSuggestEnabled() || s.chat.running {
		return ""
	}
	if q := strings.TrimSpace(s.sug.highlightQuote); q != "" {
		return q
	}
	// When no LLM suggester is configured (offline / headless tests), derive a
	// restrained local highlight only for clear decision questions or explicit
	// user-action imperatives.
	if s.suggester == nil {
		return extractLocalHighlightQuote(agentText)
	}
	return ""
}

// highlightedMarkdownOpts returns a shallow copy of baseOpts with a custom
// paragraph Block renderer ONLY when marked contains an active <mark> highlight
// for message m. Every other message uses baseOpts untouched with zero overhead.
func (s *Shell) highlightedMarkdownOpts(m *message, marked string, baseOpts *markdown.Options) *markdown.Options {
	if baseOpts == nil || m == nil || marked == m.text || !strings.Contains(marked, "<mark>") {
		return baseOpts
	}
	hOpts := markdown.Options{
		Theme:          baseOpts.Theme,
		Extensions:     baseOpts.Extensions,
		OnLink:         baseOpts.OnLink,
		LinkMenu:       baseOpts.LinkMenu,
		Preview:        baseOpts.Preview,
		LinkIcon:       baseOpts.LinkIcon,
		LinkColor:      baseOpts.LinkColor,
		OnTask:         baseOpts.OnTask,
		Resolve:        baseOpts.Resolve,
		CodeLink:       baseOpts.CodeLink,
		Anchor:         baseOpts.Anchor,
		AnchorBlock:    baseOpts.AnchorBlock,
		LoadImage:      baseOpts.LoadImage,
		CodeBlock:      baseOpts.CodeBlock,
		Code:           baseOpts.Code,
		WrapCode:       baseOpts.WrapCode,
		Math:           baseOpts.Math,
		InlineMath:     baseOpts.InlineMath,
		HTML:           baseOpts.HTML,
		Reveal:         baseOpts.Reveal,
		ShareSelection: baseOpts.ShareSelection,
	}
	prevBlock := baseOpts.Block
	msgID := m.id
	hOpts.Block = func(d *parser.Document, i int) bool {
		if prevBlock != nil && prevBlock(d, i) {
			return true
		}
		return s.renderHandDrawnHighlightedParagraph(d, i, msgID, &hOpts)
	}
	return &hOpts
}

type hdInlineState struct {
	weight    style.Weight
	italic    bool
	underline bool
	strike    bool
	code      bool
	mark      bool
}

// renderHandDrawnHighlightedParagraph intercepts ONLY the single prose paragraph
// containing <mark>...</mark>, painting an organic 2-pass chisel-tip highlighter
// brush stroke underneath a real selectable ui.RichText and recording its exact
// window-DIP coordinates for the dynamic curved pointer arrow below.
func (s *Shell) renderHandDrawnHighlightedParagraph(d *parser.Document, blockIdx int, msgID int, opts *markdown.Options) bool {
	if d == nil || blockIdx <= 0 || blockIdx >= d.Len() {
		return false
	}
	b := d.Block(blockIdx)
	if b.Kind != parser.Paragraph || b.Parent < 0 || b.Parent >= d.Len() {
		return false
	}
	parentKind := d.Block(b.Parent).Kind
	if parentKind != parser.Root && parentKind != parser.Item {
		return false
	}

	var th markdown.Theme
	if opts != nil && opts.Theme != nil {
		th = *opts.Theme
	}
	fontSize := th.FontSize
	if fontSize <= 0 {
		fontSize = 13.5
	}
	lineHeight := th.LineHeight
	if lineHeight <= 0 {
		lineHeight = 1.72
	}
	textCol := th.Text
	if !textCol.IsSet() {
		textCol = theme.Ink
	}
	strongWeight := th.StrongWeight
	if strongWeight == 0 {
		strongWeight = 600
	}
	inlineCodeScale := th.InlineCodeSize
	if inlineCodeScale <= 0 {
		inlineCodeScale = 0.89
	}

	spans, markRanges, ok := extractHandDrawnMarkSpans(d, blockIdx, fontSize, strongWeight, inlineCodeScale, &th)
	if !ok || len(markRanges) == 0 || len(spans) == 0 {
		return false
	}

	baseStyle := style.Of(
		style.FontSize(fontSize),
		style.LineHeight(lineHeight),
		style.TextColor(textCol),
	)

	var cachedW float32
	var cachedFont string
	var cachedRects []ui.Rect

	ui.Box().Style(style.Width(style.Fill), style.Position(style.Relative)).Children(func() {
		ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0)).Draw(func(p *ui.Painter, bounds ui.Rect) {
			if bounds.W <= 6 || bounds.H <= 4 {
				return
			}
			winFont := p.Theme().Font
			if cachedRects == nil || math.Abs(float64(bounds.W-cachedW)) > 0.25 || winFont != cachedFont {
				shapeSt := baseStyle
				if winFont != "" {
					shapeSt = style.Of(style.Font(winFont), shapeSt)
				}
				lay := ui.ShapeRichText(spans, shapeSt, bounds.W)
				cachedRects = cachedRects[:0]
				for _, mr := range markRanges {
					for _, sr := range lay.Selection(mr[0], mr[1]) {
						if sr.W > 1 && sr.H > 2 {
							cachedRects = append(cachedRects, ui.Rect{X: sr.X, Y: sr.Y, W: sr.W, H: sr.H})
						}
					}
				}
				cachedW = bounds.W
				cachedFont = winFont
			}
			if len(cachedRects) == 0 {
				return
			}

			// Record live window-DIP coordinates of the highlighted phrase so the
			// curved pointer arrow dynamically aims from this highlight down to the pill.
			firstR := cachedRects[0]
			lastR := cachedRects[len(cachedRects)-1]
			hlLeft := bounds.X + firstR.X
			hlRight := bounds.X + lastR.X + lastR.W
			for _, r := range cachedRects {
				if lx := bounds.X + r.X; lx < hlLeft {
					hlLeft = lx
				}
				if rx := bounds.X + r.X + r.W; rx > hlRight {
					hlRight = rx
				}
			}
			s.sug.hlMsgID = msgID
			s.sug.hlLeftWinX = hlLeft
			s.sug.hlRightWinX = hlRight
			s.sug.hlBottomWinY = bounds.Y + lastR.Y + lastR.H

			s.paintHandDrawnMarkerRects(p, bounds, msgID, blockIdx, cachedRects)
		})

		ui.RichText(func() {
			ui.Spans(spans)
		}).Style(baseStyle)
	})
	return true
}

func extractHandDrawnMarkSpans(
	d *parser.Document,
	blockIdx int,
	baseSize float32,
	strongWeight style.Weight,
	inlineCodeScale float32,
	th *markdown.Theme,
) ([]ui.Span, [][2]int, bool) {
	inls := d.Inlines(blockIdx)
	if len(inls) == 0 {
		return nil, nil, false
	}

	var spans []ui.Span
	var markRanges [][2]int
	curRunes := 0
	markOpenAt := -1
	var htmlStack []string

	syncHTML := func(base hdInlineState) hdInlineState {
		st := base
		for _, tag := range htmlStack {
			switch tag {
			case "mark":
				st.mark = true
			case "b", "strong":
				st.weight = strongWeight
			case "i", "em":
				st.italic = true
			case "u", "ins":
				st.underline = true
			case "s", "del", "strike":
				st.strike = true
			}
		}
		return st
	}

	emit := func(txt string, st hdInlineState) {
		if txt == "" {
			return
		}
		if st.mark && markOpenAt < 0 {
			markOpenAt = curRunes
		} else if !st.mark && markOpenAt >= 0 {
			if curRunes > markOpenAt {
				markRanges = append(markRanges, [2]int{markOpenAt, curRunes})
			}
			markOpenAt = -1
		}

		var attrs []style.Attr
		if st.weight != 0 {
			attrs = append(attrs, style.FontWeight(st.weight))
		}
		if st.italic {
			attrs = append(attrs, style.Italic(true))
		}
		if st.underline {
			attrs = append(attrs, style.Underline(true))
		}
		if st.strike {
			attrs = append(attrs, style.Strikethrough(true))
		}
		if st.code {
			if th.CodeFont != "" {
				attrs = append(attrs, style.Font(th.CodeFont))
			}
			attrs = append(attrs, style.FontSize(baseSize*inlineCodeScale))
			if th.CodeBackground.IsSet() {
				attrs = append(attrs, style.Background(th.CodeBackground))
			}
			if th.Code.IsSet() {
				attrs = append(attrs, style.TextColor(th.Code))
			}
		} else if st.weight >= strongWeight && th.Strong.IsSet() && th.Strong != th.Text {
			attrs = append(attrs, style.TextColor(th.Strong))
		}

		spans = append(spans, ui.Span{
			Text:  txt,
			Style: style.Of(attrs...),
		})
		curRunes += utf8.RuneCountInString(txt)
	}

	var walk func(from, to int, base hdInlineState) bool
	walk = func(from, to int, base hdInlineState) bool {
		for k := from; k < to; k = inls[k].Next {
			n := &inls[k]
			switch n.Kind {
			case parser.Text:
				emit(n.Text, syncHTML(base))
			case parser.SoftBreak:
				emit(" ", syncHTML(base))
			case parser.LineBreak:
				emit("\n", syncHTML(base))
			case parser.Code:
				cs := syncHTML(base)
				cs.code = true
				emit(n.Text, cs)
			case parser.Mention, parser.Reference:
				emit(n.Text, syncHTML(base))
			case parser.Emphasis:
				cs := base
				cs.italic = true
				if !walk(k+1, n.Next, cs) {
					return false
				}
			case parser.Strong:
				cs := base
				cs.weight = strongWeight
				if !walk(k+1, n.Next, cs) {
					return false
				}
			case parser.Strikethrough:
				cs := base
				cs.strike = true
				if !walk(k+1, n.Next, cs) {
					return false
				}
			case parser.HTML:
				raw := strings.TrimSpace(n.Text)
				if !strings.HasPrefix(raw, "<") || !strings.HasSuffix(raw, ">") {
					return false
				}
				inner := strings.ToLower(strings.TrimSpace(raw[1 : len(raw)-1]))
				if inner == "br" || inner == "br/" || inner == "br /" {
					emit("\n", syncHTML(base))
					continue
				}
				closing := strings.HasPrefix(inner, "/")
				tagName := strings.TrimSpace(strings.TrimPrefix(inner, "/"))
				if sp := strings.IndexAny(tagName, " \t"); sp >= 0 {
					if closing {
						return false
					}
					tagName = tagName[:sp]
				}
				switch tagName {
				case "mark", "b", "strong", "i", "em", "u", "ins", "s", "del", "strike":
					if !closing {
						htmlStack = append(htmlStack, tagName)
					} else {
						for idx := len(htmlStack) - 1; idx >= 0; idx-- {
							if htmlStack[idx] == tagName {
								htmlStack = append(htmlStack[:idx], htmlStack[idx+1:]...)
								break
							}
						}
						if tagName == "mark" && markOpenAt >= 0 {
							stillMarked := false
							for _, t := range htmlStack {
								if t == "mark" {
									stillMarked = true
									break
								}
							}
							if !stillMarked {
								if curRunes > markOpenAt {
									markRanges = append(markRanges, [2]int{markOpenAt, curRunes})
								}
								markOpenAt = -1
							}
						}
					}
				default:
					// Unknown inline HTML tag: defer to native markdown.View.
					return false
				}
			default:
				// Links, images, math, footnotes: defer cleanly to native markdown.View.
				return false
			}
		}
		return true
	}

	if !walk(0, len(inls), hdInlineState{}) {
		return nil, nil, false
	}
	if markOpenAt >= 0 && curRunes > markOpenAt {
		markRanges = append(markRanges, [2]int{markOpenAt, curRunes})
	}
	if len(markRanges) == 0 {
		return nil, nil, false
	}
	return spans, markRanges, true
}

// markerNoise returns a deterministic organic wobble in [-1, +1] for (seed, step)
// so hand-drawn brush contours look genuinely sketched yet never jitter on repaint.
func markerNoise(seed uint32, step uint32) float32 {
	x := seed*747796405 + step*2891336453 + 277803737
	x = ((x >> ((x >> 28) + 4)) ^ x) * 277803737
	x = (x >> 22) ^ x
	return float32(int32(x&0xFFFF)-32768) / 32768.0
}

func (s *Shell) paintHandDrawnMarkerRects(p *ui.Painter, bounds ui.Rect, msgID int, blockIdx int, rects []ui.Rect) {
	live := s.panel != nil && !s.reduceMotion()
	revealAt := s.sug.revealAt

	totalProg := float32(1)
	if live && !revealAt.IsZero() {
		elapsed := p.Now().Sub(revealAt)
		if elapsed < 0 {
			elapsed = 0
		}
		dur := 230 * time.Millisecond
		if len(rects) > 1 {
			dur = 290 * time.Millisecond
		}
		raw := float32(elapsed) / float32(dur)
		if raw < 1 {
			totalProg = raw
			p.AnimationFrame()
		}
	}

	primaryCol := markerWashPrimaryColor()
	coreCol := markerWashCoreColor()
	edgeCol := markerBottomEdgeInkColor()

	n := len(rects)
	for li, r := range rects {
		// Stagger multi-line highlighter strokes naturally left-to-right line by line.
		lineT := float32(1)
		if totalProg < 1 {
			segSpan := float32(1) / float32(max(n, 1))
			startAt := float32(li) * segSpan * 0.72
			span := 1 - startAt
			if span <= 0.01 {
				span = 1
			}
			lineT = easeOutCubicF((totalProg - startAt) / span)
			if lineT <= 0.01 {
				continue
			}
		}

		seed := uint32(msgID*131 + blockIdx*37 + li*19 + 7)
		leftX := max(bounds.X-2.5, bounds.X+r.X-3.4+markerNoise(seed, 1)*0.7)
		fullRightX := min(bounds.X+bounds.W+3.0, bounds.X+r.X+r.W+3.8+markerNoise(seed, 2)*0.8)
		rightX := leftX + (fullRightX-leftX)*lineT
		if rightX-leftX < 3.5 {
			continue
		}

		// Keep breathing room between wrapped lines so 2-line highlights look
		// like two natural marker strokes rather than one fused green block.
		topY := bounds.Y + r.Y + r.H*0.11
		botY := bounds.Y + r.Y + r.H*0.89
		h := botY - topY
		if h < 6 {
			continue
		}

		// Pass 1: Broad organic chisel-tip highlighter wash.
		washPath, botEdge := buildMarkerBrushPath(leftX, rightX, topY, botY, seed, 2.2, 1.05)
		p.FillPath(&washPath, primaryCol)

		// Pass 2: Slightly offset inner pigment band (gives real felt-marker depth).
		if rightX-leftX > 10 {
			corePath, _ := buildMarkerBrushPath(
				leftX+1.6, max(leftX+5.0, rightX-1.3),
				topY+h*0.18, botY-h*0.04,
				seed+97, 1.8, 0.80,
			)
			p.FillPath(&corePath, coreCol)
		}

		// Pass 3: Subtle bottom-edge ink pooling trace along the lower nib contour.
		p.StrokePath(&botEdge, 1.05, edgeCol)
	}
}

// buildMarkerBrushPath constructs an organic hand-sketched chisel-marker stroke
// with slightly angled nib ends (~8-10 deg right-handed slant), softly rounded
// brush lift corners, and subtle multi-segment Bézier edge wobble.
func buildMarkerBrushPath(leftX, rightX, topY, botY float32, seed uint32, nibSlant, wobbleAmp float32) (ui.Path, ui.Path) {
	w := rightX - leftX
	h := botY - topY

	// Subtle overall hand drift across the phrase (±0.65px) so it isn't ruler-level.
	drift := markerNoise(seed, 10) * 0.65 * wobbleAmp
	midBow := markerNoise(seed, 11) * 0.75 * wobbleAmp

	tlX := leftX + nibSlant
	tlY := topY + markerNoise(seed, 12)*0.65*wobbleAmp - drift*0.5
	blX := leftX
	blY := botY + markerNoise(seed, 13)*0.65*wobbleAmp - drift*0.5

	trX := rightX + nibSlant*0.85
	trY := topY + markerNoise(seed, 14)*0.70*wobbleAmp + drift*0.5
	brX := rightX - 0.35
	brY := botY + markerNoise(seed, 15)*0.70*wobbleAmp + drift*0.5

	// Three organic segments along top and bottom contours.
	t1X := tlX + (trX-tlX)*0.33
	t2X := tlX + (trX-tlX)*0.67
	t1Y := topY + midBow + markerNoise(seed, 20)*0.95*wobbleAmp
	t2Y := topY + midBow*0.7 + markerNoise(seed, 21)*0.95*wobbleAmp

	b2X := blX + (brX-blX)*0.66
	b1X := blX + (brX-blX)*0.33
	b2Y := botY + midBow*0.8 + markerNoise(seed, 22)*0.95*wobbleAmp
	b1Y := botY + midBow + markerNoise(seed, 23)*0.95*wobbleAmp

	capBulge := min(2.2, max(0.9, w*0.04))

	var brush ui.Path
	// Start just inside top-left corner and sweep organically right along top edge.
	brush.MoveTo(tlX+1.4, tlY)
	if w < 36 {
		brush.QuadTo((tlX+trX)*0.5, t1Y, max(tlX+1.6, trX-1.4), trY)
	} else {
		midTX := (t1X + t2X) * 0.5
		midTY := (t1Y + t2Y) * 0.5
		brush.QuadTo(t1X, t1Y, midTX, midTY)
		brush.QuadTo(t2X, t2Y, trX-1.4, trY)
	}

	// Right angled chisel cap (soft felt-tip lift).
	brush.QuadTo(trX+capBulge*0.7, trY+h*0.18, (trX+brX)*0.5+capBulge, (trY+brY)*0.5)
	brush.QuadTo(brX+capBulge*0.6, brY-h*0.16, max(blX+1.4, brX-1.4), brY)

	// Sweep right-to-left along uneven bottom edge.
	if w < 36 {
		brush.QuadTo((blX+brX)*0.5, b1Y, blX+1.4, blY)
	} else {
		midBX := (b1X + b2X) * 0.5
		midBY := (b1Y + b2Y) * 0.5
		brush.QuadTo(b2X, b2Y, midBX, midBY)
		brush.QuadTo(b1X, b1Y, blX+1.4, blY)
	}

	// Left angled chisel touchdown cap.
	brush.QuadTo(blX-capBulge*0.7, blY-h*0.18, (tlX+blX)*0.5-capBulge, (tlY+blY)*0.5)
	brush.QuadTo(tlX-capBulge*0.5, tlY+h*0.16, tlX+1.4, tlY)
	brush.Close()

	// Matching bottom nib ink-pooling stroke.
	var botEdge ui.Path
	botEdge.Cap(ui.RoundCap).Join(ui.RoundJoin)
	botEdge.MoveTo(blX+1.8, blY-0.3)
	if w < 36 {
		botEdge.QuadTo((blX+brX)*0.5, b1Y-0.25, max(blX+2.0, brX-1.8), brY-0.3)
	} else {
		midBX := (b1X + b2X) * 0.5
		midBY := (b1Y + b2Y) * 0.5
		botEdge.QuadTo(b1X, b1Y-0.25, midBX, midBY-0.25)
		botEdge.QuadTo(b2X, b2Y-0.25, max(blX+2.0, brX-1.8), brY-0.3)
	}

	return brush, botEdge
}

func clampF(v, lo, hi float32) float32 {
	if hi < lo {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// highlightedAgentText returns m.text with an inline <mark> around the active
// highlight quote when m is the latest completed assistant message. m.text
// itself is NEVER mutated, so copy/export/persistence remain pure Markdown.
func (s *Shell) highlightedAgentText(m *message) string {
	if m == nil {
		return ""
	}
	if !m.done || m.provisional || m.text == "" {
		return m.text
	}
	base := normalizeDigitLeadingInlineMath(m.text)
	if m.id != s.latestCompletedAgentMsgID() {
		return base
	}
	quote := s.activeHighlightQuote(base)
	if quote == "" {
		return base
	}
	return applyHighlightMark(base, quote)
}

// applyHighlightMark wraps the first verbatim occurrence of quote inside prose
// (outside fenced code blocks, inline code spans, and existing HTML tags) with
// <mark>...</mark>. If quote cannot be matched cleanly within a single paragraph,
// mdText is returned unchanged.
func applyHighlightMark(mdText, quote string) string {
	q := strings.TrimSpace(quote)
	if q == "" || len([]rune(q)) < 5 || mdText == "" {
		return mdText
	}
	if strings.Contains(mdText, "<mark>") || strings.Contains(mdText, "<mark ") {
		return mdText
	}
	if strings.Contains(q, "\n\n") {
		return mdText
	}

	segs := splitMarkdownProseSegments(mdText)
	// Pass 1: exact verbatim match in a prose segment.
	for _, seg := range segs {
		if !seg.prose {
			continue
		}
		chunk := mdText[seg.start:seg.end]
		if idx := strings.Index(chunk, q); idx >= 0 {
			hit := chunk[idx : idx+len(q)]
			if !strings.Contains(hit, "\n\n") {
				pos := seg.start + idx
				return mdText[:pos] + "<mark>" + mdText[pos:pos+len(q)] + "</mark>" + mdText[pos+len(q):]
			}
		}
	}

	// Pass 2: whitespace-normalized match inside a single paragraph (handles
	// single soft line breaks or minor extra spaces in the quote).
	normQ := normalizeInlineSpaces(q)
	if len([]rune(normQ)) < 5 {
		return mdText
	}
	for _, seg := range segs {
		if !seg.prose {
			continue
		}
		if start, end, ok := findNormalizedSpan(mdText[seg.start:seg.end], normQ); ok {
			hit := mdText[seg.start+start : seg.start+end]
			if !strings.Contains(hit, "\n\n") && !strings.ContainsAny(hit, "`<>") {
				return mdText[:seg.start+start] + "<mark>" + hit + "</mark>" + mdText[seg.start+end:]
			}
		}
	}
	return mdText
}

type mdSeg struct {
	start int
	end   int
	prose bool
}

// splitMarkdownProseSegments splits Markdown into safe prose spans vs protected
// fenced code blocks, inline code spans, and HTML tags.
func splitMarkdownProseSegments(src string) []mdSeg {
	var segs []mdSeg
	n := len(src)
	i := 0
	proseStart := 0
	flushProse := func(end int) {
		if end > proseStart {
			segs = append(segs, mdSeg{start: proseStart, end: end, prose: true})
		}
	}

	for i < n {
		atLineStart := i == 0 || src[i-1] == '\n'
		// Fenced code block (``` or ~~~)
		if atLineStart && (strings.HasPrefix(src[i:], "```") || strings.HasPrefix(src[i:], "~~~")) {
			flushProse(i)
			fence := src[i : i+3]
			j := i + 3
			for j < n && src[j] != '\n' {
				j++
			}
			for j < n {
				if src[j] == '\n' {
					nextLine := j + 1
					if nextLine < n && strings.HasPrefix(src[nextLine:], fence) {
						k := nextLine + 3
						for k < n && src[k] != '\n' {
							k++
						}
						j = k
						break
					}
				}
				j++
			}
			segs = append(segs, mdSeg{start: i, end: j, prose: false})
			i = j
			proseStart = i
			continue
		}
		// Inline code span (`...`)
		if src[i] == '`' {
			ticks := 0
			for i+ticks < n && src[i+ticks] == '`' {
				ticks++
			}
			delim := src[i : i+ticks]
			if closeRel := strings.Index(src[i+ticks:], delim); closeRel >= 0 {
				flushProse(i)
				end := i + ticks + closeRel + ticks
				segs = append(segs, mdSeg{start: i, end: end, prose: false})
				i = end
				proseStart = i
				continue
			}
		}
		// Raw HTML tag (<tag ...>)
		if src[i] == '<' {
			if closeRel := strings.IndexByte(src[i+1:], '>'); closeRel > 0 && closeRel < 64 {
				tagBody := src[i+1 : i+1+closeRel]
				if !strings.ContainsAny(tagBody, "\n<") && (unicode.IsLetter(rune(tagBody[0])) || tagBody[0] == '/') {
					flushProse(i)
					end := i + 1 + closeRel + 1
					segs = append(segs, mdSeg{start: i, end: end, prose: false})
					i = end
					proseStart = i
					continue
				}
			}
		}
		i++
	}
	flushProse(n)
	return segs
}

func normalizeInlineSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func findNormalizedSpan(chunk, normNeedle string) (int, int, bool) {
	var buf strings.Builder
	var mapIdx []int
	inSpace := false
	for i, r := range chunk {
		if unicode.IsSpace(r) {
			if buf.Len() > 0 && !inSpace {
				buf.WriteByte(' ')
				mapIdx = append(mapIdx, i)
				inSpace = true
			}
			continue
		}
		inSpace = false
		startByte := i
		buf.WriteRune(r)
		for len(mapIdx) < buf.Len() {
			mapIdx = append(mapIdx, startByte)
		}
	}
	hay := strings.TrimRight(buf.String(), " ")
	pos := strings.Index(hay, normNeedle)
	if pos < 0 || pos >= len(mapIdx) {
		return 0, 0, false
	}
	endPos := pos + len(normNeedle) - 1
	if endPos >= len(mapIdx) {
		return 0, 0, false
	}
	origStart := mapIdx[pos]
	// Advance past the final matched rune.
	origEnd := mapIdx[endPos]
	if origEnd < len(chunk) {
		for _, r := range chunk[origEnd:] {
			origEnd += len(string(r))
			break
		}
	}
	if origStart < 0 || origEnd <= origStart || origEnd > len(chunk) {
		return 0, 0, false
	}
	return origStart, origEnd, true
}

// extractLocalHighlightQuote scans prose sentences of an assistant reply to
// locate a single high-signal decision question or user-action instruction when
// no LLM suggester is active. Returns "" for plain informational replies.
func extractLocalHighlightQuote(mdText string) string {
	if strings.TrimSpace(mdText) == "" {
		return ""
	}
	var best string
	bestScore := 0
	for _, seg := range splitMarkdownProseSegments(mdText) {
		if !seg.prose {
			continue
		}
		for _, line := range strings.Split(mdText[seg.start:seg.end], "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "|") {
				continue
			}
			// Strip leading list bullet without altering the matched substring inside prose.
			trimmed = strings.TrimLeft(trimmed, "-*• ")
			for _, sent := range splitSentences(trimmed) {
				s := strings.TrimSpace(sent)
				rc := len([]rune(s))
				if rc < 8 || rc > 110 {
					continue
				}
				low := strings.ToLower(s)
				score := 0
				isQ := strings.HasSuffix(s, "？") || strings.HasSuffix(s, "?")
				if isQ && containsAny(low, "要不要", "是否需要", "是否", "想先", "更倾向", "还是", "选哪", "可以吗", "好不好", "吗？", "would you like", "do you want", "should i", "which option", "prefer") {
					score = 95
				} else if containsAny(low, "请先", "请点击", "请在", "需要你", "麻烦先", "please click", "please open", "please authorize", "please confirm", "let me know once") {
					score = 90
				} else if isQ && rc >= 10 {
					score = 70
				}
				if score > bestScore {
					bestScore = score
					best = s
				}
			}
		}
	}
	if bestScore < 70 {
		return ""
	}
	return best
}

func splitSentences(line string) []string {
	var out []string
	start := 0
	runes := []rune(line)
	for i, r := range runes {
		if r == '。' || r == '？' || r == '！' || r == '?' || r == '!' || (r == '.' && (i+1 == len(runes) || runes[i+1] == ' ')) {
			part := strings.TrimSpace(string(runes[start : i+1]))
			if part != "" {
				out = append(out, part)
			}
			start = i + 1
		}
	}
	if start < len(runes) {
		if tail := strings.TrimSpace(string(runes[start:])); tail != "" {
			out = append(out, tail)
		}
	}
	return out
}

// splitLeadTail splits a suggestion prompt into an Amp-style bold core lead and
// a muted gray continuation tail when natural punctuation exists.
func splitLeadTail(prompt string) (lead, tail string) {
	p := strings.TrimSpace(prompt)
	if p == "" {
		return "", ""
	}
	// Try natural Chinese clause separators first.
	for _, sep := range []string{"，", "；", "：", "——", "、"} {
		if idx := strings.Index(p, sep); idx > 0 {
			l := p[:idx]
			t := p[idx:]
			if lr, tr := len([]rune(l)), len([]rune(t)); lr >= 4 && lr <= 22 && tr >= 3 {
				return l, t
			}
		}
	}
	// English comma / semicolon split.
	for _, sep := range []string{", ", "; ", " — "} {
		if idx := strings.Index(p, sep); idx > 0 {
			l := p[:idx]
			t := p[idx:]
			if len(l) >= 8 && len(l) <= 38 && len(t) >= 5 {
				return l, t
			}
		}
	}
	return p, ""
}

func easeOutCubicF(t float32) float32 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	inv := 1 - t
	return 1 - inv*inv*inv
}

// renderSuggestionPointerArrow paints Amp's signature hand-drawn quarter-arc
// green arrow pointing cleanly down into the recommended suggested reply pill.
//
// Keeps a locked ~1.2:1 quarter-circle aspect ratio (~37x30 DIPs) so the arc
// stays round and balanced (never stretched into a flat diagonal line), while
// sliding gently along the target pill toward the highlighted phrase above.
// On live windows it animates an ink draw-in via Path.Trim over 260ms at 120fps
// and settles at 0 idle CPU; in headless tests it paints immediately at t=1.
func (s *Shell) renderSuggestionPointerArrow(key string, recIdx int, pillSizes []ui.Reader[ui.Size], revealAt time.Time) func() {
	if recIdx < 0 || recIdx >= len(pillSizes) {
		return nil
	}
	live := s.panel != nil && !s.reduceMotion()
	el := ui.Box().Key(key).Style(
		style.Width(style.Fill), style.Height(36), style.NoShrink(true),
	)
	wireEffect := func() {
		hasReader := false
		for _, szR := range pillSizes {
			if szR != nil {
				hasReader = true
				break
			}
		}
		if !hasReader {
			return
		}
		szSigCount := 0
		for _, szR := range pillSizes {
			if szR != nil {
				szSigCount++
			}
		}
		if szSigCount == 0 {
			return
		}
		ui.Watch(func() [8]ui.Size {
			var out [8]ui.Size
			k := 0
			for _, szR := range pillSizes {
				if szR != nil && k < len(out) {
					out[k] = szR.Get()
					k++
				}
			}
			return out
		}, func(_, _ [8]ui.Size) {
			if el.Valid() {
				el.Repaint()
			}
		})
	}
	el.Draw(func(p *ui.Painter, bounds ui.Rect) {
		if bounds.W <= 48 || bounds.H <= 14 {
			return
		}
		// Compute target pill's horizontal span [x, x+targetW] from live measured pill widths.
		const gap = float32(8)
		var x float32
		targetW := float32(0)
		wrapped := false
		for i, szR := range pillSizes {
			var w float32
			if szR != nil {
				w = szR.Peek().Width
			}
			if w <= 0 {
				w = 190
			}
			if i > 0 && x+w > bounds.W {
				if i <= recIdx {
					// Recommended pill wrapped onto a second line: skip arrow
					// rather than crossing over row 1 pills.
					wrapped = true
					break
				}
				break
			}
			if i == recIdx {
				targetW = w
				break
			}
			x += w + gap
		}
		if wrapped || targetW <= 0 {
			return
		}

		// Golden quarter-arc dimensions (~37 x 30 DIPs, matching Amp's plump circular arc).
		const arcW = float32(37.0)

		pillMinLanding := x + min(46, targetW*0.32)
		pillMaxLanding := x + max(48, min(155, targetW*0.62))
		relEndX := clampF(x+targetW*0.38, pillMinLanding, pillMaxLanding)

		latestID := s.latestCompletedAgentMsgID()
		hasAnchor := latestID > 0 &&
			s.sug.hlMsgID == latestID &&
			s.sug.hlRightWinX > s.sug.hlLeftWinX &&
			s.sug.hlBottomWinY > 0 &&
			s.sug.hlBottomWinY <= bounds.Y+18

		hlL := float32(0)
		if hasAnchor {
			hlL = s.sug.hlLeftWinX - bounds.X
			hlR := s.sug.hlRightWinX - bounds.X
			hlMid := (hlL + hlR) * 0.5
			// Gently slide the arrow's landing spot along the top of the pill toward
			// the highlighted sentence without stretching the arrow's curvature.
			relEndX = clampF(relEndX+(hlMid-relEndX)*0.22, pillMinLanding, pillMaxLanding)
		}
		relEndX = clampF(relEndX, 26, bounds.W-26)

		// Prefer the natural LTR clockwise quarter-arc (upper-left -> down into pill,
		// like Amp); mirror to upper-right ONLY when near the left edge or when the
		// highlighted phrase starts strictly far to the right of the entire pill.
		fromLeft := relEndX >= arcW+11
		if fromLeft && hasAnchor && hlL > x+targetW+28 && relEndX+arcW <= bounds.W-12 {
			fromLeft = false
		}

		var relStartX float32
		if fromLeft {
			relStartX = max(10, relEndX-arcW)
		} else {
			relStartX = min(bounds.W-10, relEndX+arcW)
		}

		startX := bounds.X + relStartX
		endX := bounds.X + relEndX
		startY := bounds.Y + 3.0
		endY := bounds.Y + bounds.H - 3.0
		dx := endX - startX
		dy := endY - startY

		progress := float32(1)
		if live && !revealAt.IsZero() {
			elapsed := p.Now().Sub(revealAt) - 105*time.Millisecond
			if elapsed <= 0 {
				p.AnimationFrame()
				return
			}
			raw := float32(elapsed) / float32(255*time.Millisecond)
			if raw < 1 {
				progress = raw
				p.AnimationFrame()
			}
		}

		col := calloutArrowColor()
		shaftT := easeOutCubicF(progress)

		// Plump quarter-circle Cubic Bézier arc: gentle ~6 deg departure at top,
		// full round outward belly, and steep ~76 deg downward arrival into pill.
		c1x := startX + dx*0.54
		c1y := startY + dy*0.06
		c2x := endX - dx*0.11
		c2y := startY + dy*0.46
		ang := math.Atan2(float64(endY-c2y), float64(endX-c2x))

		// End shaft 0.5px shy of vertex so the V tip stays crisp with zero cap lump.
		shaftEndX := endX - float32(math.Cos(ang)*0.5)
		shaftEndY := endY - float32(math.Sin(ang)*0.5)

		var shaft ui.Path
		shaft.Cap(ui.RoundCap).Join(ui.RoundJoin)
		shaft.MoveTo(startX, startY).CubeTo(c1x, c1y, c2x, c2y, shaftEndX, shaftEndY)
		p.StrokePath(shaft.Trim(0, shaftT), 2.2, col)

		// Crisp, airy open "∨" arrowhead evenly cradling the nearly-vertical shaft
		// (both wings sit cleanly on opposite sides of vertical, never folding onto shaft).
		if progress > 0.68 {
			headT := easeOutCubicF((progress - 0.68) / 0.32)
			sign := 1.0
			if dx < 0 {
				sign = -1.0
			}
			aOuter := ang + math.Pi - sign*0.59
			aInner := ang + math.Pi + sign*0.55
			const lOuter = 9.6
			const lInner = 9.0

			ox := endX + float32(math.Cos(aOuter)*lOuter)
			oy := endY + float32(math.Sin(aOuter)*lOuter)
			ix := endX + float32(math.Cos(aInner)*lInner)
			iy := endY + float32(math.Sin(aInner)*lInner)

			// Subtle 0.4px pen-stroke grace on each wing.
			mOx := (endX+ox)*0.5 + float32(math.Cos(aOuter-sign*0.30)*0.45)
			mOy := (endY+oy)*0.5 + float32(math.Sin(aOuter-sign*0.30)*0.45)
			mIx := (endX+ix)*0.5 + float32(math.Cos(aInner+sign*0.30)*0.35)
			mIy := (endY+iy)*0.5 + float32(math.Sin(aInner+sign*0.30)*0.35)

			var w1, w2 ui.Path
			w1.Cap(ui.RoundCap).Join(ui.RoundJoin)
			w1.MoveTo(endX, endY).QuadTo(mOx, mOy, ox, oy)
			w2.Cap(ui.RoundCap).Join(ui.RoundJoin)
			w2.MoveTo(endX, endY).QuadTo(mIx, mIy, ix, iy)
			p.StrokePath(w1.Trim(0, headT), 2.2, col)
			p.StrokePath(w2.Trim(0, headT), 2.2, col)
		}
	})
	return wireEffect
}
