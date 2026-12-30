package readex

import (
	"strings"
	"unicode"
)

const (
	defaultContextRunes = 3200
	maxOutlineHeading   = 60
	// minQuotePrefix is the shortest quote prefix accepted as a match when the
	// whole quote is not in the document.
	minQuotePrefix = 12
)

type docHeading struct {
	pos   int // rune offset of the heading's line
	level int
	text  string
}

// ExtractSectionContext finds quoteText in docMarkdown and returns the nearest
// preceding heading (without its '#' marks) and an excerpt of at most maxRunes
// runes (3200 when maxRunes <= 0) around that section. A document that fits is
// returned whole; a longer one is cut to the section, after a compact outline
// of its headings. When the quote is not found, heading is empty and the
// excerpt starts at the top of the document.
func ExtractSectionContext(docMarkdown, quoteText string, maxRunes int) (heading string, excerpt string) {
	if maxRunes <= 0 {
		maxRunes = defaultContextRunes
	}
	doc := []rune(docMarkdown)
	headings := scanHeadings(doc)
	start, end, matched := locateQuote(doc, []rune(quoteText))

	secStart, secEnd := 0, len(doc)
	if matched {
		for _, h := range headings {
			if h.pos > start {
				secEnd = h.pos
				break
			}
			heading, secStart = h.text, h.pos
		}
	}

	if len(doc) <= maxRunes {
		return heading, strings.TrimSpace(docMarkdown)
	}

	outline := buildOutline(headings, maxRunes/3)
	budget := maxRunes - len([]rune(outline))
	const ellipsisRunes = 4 // "…\n" before and "\n…" after
	mark := budget > 4*ellipsisRunes
	if mark {
		budget -= ellipsisRunes
	}

	var from int
	if secEnd-secStart <= budget {
		// The whole section fits: share what is left between both sides.
		from = secStart - (budget-(secEnd-secStart))/2
		if !matched {
			from = 0
		}
	} else {
		// Center on the quote (its beginning, if it is longer than the window).
		from = secStart
		if matched {
			from = start + min(end-start, budget)/2 - budget/2
			from = max(min(from, secEnd-budget), secStart)
		}
	}
	from = max(min(from, len(doc)-budget), 0)
	to := min(from+budget, len(doc))

	body := strings.TrimSpace(string(doc[from:to]))
	if mark {
		if from > 0 {
			body = "…\n" + body
		}
		if to < len(doc) {
			body += "\n…"
		}
	}
	return heading, outline + body
}

// scanHeadings lists the #, ##, and ### headings outside fenced code blocks.
func scanHeadings(doc []rune) []docHeading {
	var out []docHeading
	fence := ""
	for pos := 0; pos < len(doc); {
		eol := pos
		for eol < len(doc) && doc[eol] != '\n' {
			eol++
		}
		raw := string(doc[pos:eol])
		line := strings.TrimSpace(raw)
		indent := len(raw) - len(strings.TrimLeft(raw, " \t"))
		switch {
		case fence != "":
			if strings.HasPrefix(line, fence) && strings.Trim(line, fence[:1]) == "" {
				fence = ""
			}
		case strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~"):
			n := len(line) - len(strings.TrimLeft(line, line[:1]))
			fence = line[:n]
		case indent <= 3 && strings.HasPrefix(line, "#"):
			rest := strings.TrimLeft(line, "#")
			level := len(line) - len(rest)
			if level > 3 || !strings.HasPrefix(rest, " ") && !strings.HasPrefix(rest, "\t") {
				break
			}
			text := strings.TrimSpace(rest)
			// Drop an optional closing "##" run, but keep names such as "C#".
			if bare := strings.TrimRight(text, "#"); bare != text && (bare == "" || strings.HasSuffix(bare, " ")) {
				text = strings.TrimSpace(bare)
			}
			if text != "" {
				out = append(out, docHeading{pos: pos, level: level, text: text})
			}
		}
		pos = eol + 1
	}
	return out
}

// buildOutline renders the headings as a nested list of at most limit runes,
// leaving out the deepest levels first when the full list is too long.
func buildOutline(headings []docHeading, limit int) string {
	const title, tail = "文档大纲:\n", "\n"
	if len(headings) == 0 {
		return ""
	}
	fixed := len([]rune(title)) + len([]rune(tail))
	last := ""
	for level := 3; level >= 1; level-- {
		var b strings.Builder
		size, lines, complete := fixed, 0, true
		for _, h := range headings {
			if h.level > level {
				continue
			}
			text := []rune(h.text)
			if len(text) > maxOutlineHeading {
				text = append(text[:maxOutlineHeading:maxOutlineHeading], '…')
			}
			line := strings.Repeat("  ", h.level-1) + "- " + string(text) + "\n"
			n := len([]rune(line))
			if size+n > limit {
				complete = false
				break
			}
			b.WriteString(line)
			size += n
			lines++
		}
		if lines == 0 {
			continue
		}
		last = title + b.String() + tail
		if complete {
			return last
		}
	}
	return last
}

// locateQuote returns the rune range of quote in doc. It ignores whitespace
// differences, then Markdown marks and letter case (a selection of rendered
// text has neither ** nor `), then falls back to a prefix of the quote.
func locateQuote(doc, quote []rune) (start, end int, ok bool) {
	type form struct {
		doc   string
		index []int
		quote []rune
	}
	var forms []form
	for _, loose := range []bool{false, true} {
		d, index := normalizeForMatch(doc, loose)
		q, _ := normalizeForMatch(quote, loose)
		if len(q) > 0 {
			forms = append(forms, form{doc: string(d), index: index, quote: q})
		}
	}
	find := func(f form, q []rune) bool {
		at := strings.Index(f.doc, string(q))
		if at < 0 {
			return false
		}
		first := len([]rune(f.doc[:at]))
		start, end = f.index[first], f.index[first+len(q)-1]+1
		return true
	}
	for _, f := range forms {
		if find(f, f.quote) {
			return start, end, true
		}
	}
	for _, n := range []int{120, 80, 48, 24, minQuotePrefix} {
		for _, f := range forms {
			if len(f.quote) <= n {
				continue
			}
			prefix := []rune(strings.TrimSpace(string(f.quote[:n])))
			if len(prefix) > 0 && find(f, prefix) {
				return start, end, true
			}
		}
	}
	return 0, 0, false
}

// normalizeForMatch trims src and folds each whitespace run to one space. With
// loose set it also drops Markdown marks and folds case. index maps every
// output rune to its offset in src.
func normalizeForMatch(src []rune, loose bool) (out []rune, index []int) {
	space := -1
	for i, r := range src {
		if unicode.IsSpace(r) {
			if space < 0 {
				space = i
			}
			continue
		}
		if loose {
			if strings.ContainsRune("*_`#>~", r) {
				continue
			}
			r = unicode.ToLower(r)
		}
		if space >= 0 && len(out) > 0 {
			out = append(out, ' ')
			index = append(index, space)
		}
		space = -1
		out = append(out, r)
		index = append(index, i)
	}
	return out, index
}
