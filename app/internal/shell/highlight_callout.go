package shell

import (
	"math"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// Amp-style Response Highlighter + Hand-Drawn Curved Pointer Arrow.
//
// When the latest completed assistant message asks the user to make a decision,
// confirm a path, or perform a manual action (even buried several paragraphs up),
// Agent Lite:
//   1. Highlights that exact verbatim sentence in soft organic marker green
//      using MyGo's native inline <mark> renderer (zero mutation of m.text,
//      zero layout shift, safe around code blocks & inline code).
//   2. Draws a hand-drawn curved green Bézier arrow above the suggested reply
//      pills pointing straight at the recommended "(↑)" reply pill, animated at
//      120fps via Path.Trim on live windows (0 idle CPU once settled).

func highlighterMarkColor() style.Color {
	if theme.IsDark() {
		return style.RGBA(58, 174, 102, 0.34)
	}
	return style.RGBA(164, 238, 180, 0.54)
}

func calloutArrowColor() style.Color {
	if theme.IsDark() {
		return style.Hex("#86E69D")
	}
	return style.Hex("#34A85B")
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
	if m.id != s.latestCompletedAgentMsgID() {
		return m.text
	}
	quote := s.activeHighlightQuote(m.text)
	if quote == "" {
		return m.text
	}
	return applyHighlightMark(m.text, quote)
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

// renderSuggestionPointerArrow paints Amp's signature hand-drawn curved green
// arrow pointing directly at the recommended suggested reply pill.
//
// On live windows it animates an ink draw-in via Path.Trim over 260ms at 120fps
// and settles at 0 idle CPU; in headless tests it paints immediately at t=1.
func (s *Shell) renderSuggestionPointerArrow(key string, recIdx int, pillSizes []ui.Reader[ui.Size], revealAt time.Time) {
	if recIdx < 0 || recIdx >= len(pillSizes) {
		return
	}
	live := s.panel != nil && !s.reduceMotion()
	ui.Box().Key(key).Style(
		style.Width(style.Fill), style.Height(24), style.NoShrink(true),
	).Draw(func(p *ui.Painter, bounds ui.Rect) {
		if bounds.W <= 40 || bounds.H <= 8 {
			return
		}
		// Compute target pill's horizontal center from live measured pill widths.
		const gap = float32(8)
		var x float32
		targetW := float32(0)
		wrapped := false
		for i, szR := range pillSizes {
			var w float32
			if szR != nil {
				w = szR.Get().Width
			}
			if w <= 0 {
				// Before first layout measure completes, estimate cleanly.
				w = 180
			}
			if i > 0 && x+w > bounds.W {
				if i <= recIdx {
					// Recommended pill wrapped onto a second line: skip arrow
					// rather than pointing over row 1 pills.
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

		// Target just above the middle-left of the recommended pill (in window DIPs).
		relEndX := x + targetW*0.44
		if relEndX < 28 {
			relEndX = 28
		}
		if relEndX > bounds.W-28 {
			relEndX = bounds.W - 28
		}
		endX := bounds.X + relEndX
		endY := bounds.Y + bounds.H - 2.5

		// Curve gently from upper-left (or upper-right if near the left edge).
		fromLeft := relEndX >= 72
		var startX, ctrlX float32
		if fromLeft {
			startX = endX - 38
			ctrlX = endX - 6
		} else {
			startX = endX + 36
			ctrlX = endX + 6
		}
		startY := bounds.Y + 2.5
		ctrlY := bounds.Y + 4.0

		progress := float32(1)
		if live && !revealAt.IsZero() {
			elapsed := p.Now().Sub(revealAt) - 100*time.Millisecond
			if elapsed <= 0 {
				p.AnimationFrame()
				return
			}
			raw := float32(elapsed) / float32(260*time.Millisecond)
			if raw < 1 {
				progress = raw
				p.AnimationFrame()
			}
		}

		col := calloutArrowColor()
		shaftT := easeOutCubicF(progress)

		var shaft ui.Path
		shaft.Cap(ui.RoundCap).Join(ui.RoundJoin)
		shaft.MoveTo(startX, startY).QuadTo(ctrlX, ctrlY, endX, endY)
		p.StrokePath(shaft.Trim(0, shaftT), 2.1, col)

		// Draw slightly organic hand-drawn V arrowhead once the shaft approaches the tip.
		if progress > 0.70 {
			headT := easeOutCubicF((progress - 0.70) / 0.30)
			// Arrival tangent at t=1 of QuadTo(ctrl, end) is direction (end - ctrl).
			dx := endX - ctrlX
			dy := endY - ctrlY
			ang := math.Atan2(float64(dy), float64(dx))
			wingLen := 8.5

			// Left & right slightly asymmetric hand-drawn ticks.
			a1 := ang + math.Pi - 0.56
			a2 := ang + math.Pi + 0.48
			lx := endX + float32(math.Cos(a1)*wingLen)
			ly := endY + float32(math.Sin(a1)*wingLen)
			rx := endX + float32(math.Cos(a2)*(wingLen*0.92))
			ry := endY + float32(math.Sin(a2)*(wingLen*0.92))

			var w1, w2 ui.Path
			w1.Cap(ui.RoundCap).Join(ui.RoundJoin)
			w1.MoveTo(endX, endY).LineTo(lx, ly)
			w2.Cap(ui.RoundCap).Join(ui.RoundJoin)
			w2.MoveTo(endX, endY).LineTo(rx, ry)
			p.StrokePath(w1.Trim(0, headT), 2.1, col)
			p.StrokePath(w2.Trim(0, headT), 2.1, col)
		}
	})
}
