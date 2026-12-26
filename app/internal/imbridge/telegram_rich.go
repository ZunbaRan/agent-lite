package imbridge

import (
	"html"
	"net/url"
	"regexp"
	"strings"
)

// telegramPartUnits is Telegram's 4096 UTF-16 units, less the draft mark.
const telegramPartUnits = 4096 - 4

func splitTelegramText(text string) []string {
	return splitMarkdown(text, telegramPartUnits, utf16Width)
}

var (
	reHeading   = regexp.MustCompile(`^#{1,6}[ \t]+(.+?)[ \t#]*$`)
	reBullet    = regexp.MustCompile(`^(\s*)[-*+][ \t]+(.*)$`)
	reRule      = regexp.MustCompile(`^\s*(?:-{3,}|\*{3,}|_{3,})\s*$`)
	reTableRule = regexp.MustCompile(`^\s*\|?\s*:?-{2,}:?\s*(?:\|\s*:?-{2,}:?\s*)*\|?\s*$`)
)

// telegramHTML renders Markdown in the HTML Telegram takes. rich is false
// when there is nothing to format, and the text goes as it is.
func telegramHTML(md string) (out string, rich bool) {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var res []string
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if m := fenceLineRE.FindStringSubmatch(l); m != nil {
			j := i + 1
			for j < len(lines) {
				c := fenceLineRE.FindStringSubmatch(lines[j])
				if c != nil && c[1][0] == m[1][0] && len(c[1]) >= len(m[1]) && strings.TrimSpace(c[2]) == "" {
					break
				}
				j++
			}
			code := html.EscapeString(strings.Join(lines[i+1:min(j, len(lines))], "\n"))
			if lang, _, _ := strings.Cut(strings.TrimSpace(m[2]), " "); lang != "" {
				code = `<code class="language-` + html.EscapeString(lang) + `">` + code + `</code>`
			}
			res, rich, i = append(res, "<pre>"+code+"</pre>"), true, j
			continue
		}
		if strings.Contains(l, "|") && i+1 < len(lines) && strings.Contains(lines[i+1], "|") && reTableRule.MatchString(lines[i+1]) {
			j := i
			var rows []string
			for ; j < len(lines) && strings.Contains(lines[j], "|"); j++ {
				rows = append(rows, html.EscapeString(lines[j]))
			}
			res, rich, i = append(res, "<pre>"+strings.Join(rows, "\n")+"</pre>"), true, j-1
			continue
		}
		if strings.HasPrefix(l, ">") {
			j := i
			var q []string
			for ; j < len(lines) && strings.HasPrefix(lines[j], ">"); j++ {
				t, _ := inlineHTML(strings.TrimPrefix(strings.TrimPrefix(lines[j], ">"), " "), 0)
				q = append(q, t)
			}
			res, rich, i = append(res, "<blockquote>"+strings.Join(q, "\n")+"</blockquote>"), true, j-1
			continue
		}
		if m := reHeading.FindStringSubmatch(l); m != nil {
			t, _ := inlineHTML(strings.Trim(m[1], "*"), 0)
			res, rich = append(res, "<b>"+t+"</b>"), true
			continue
		}
		if reRule.MatchString(l) {
			res, rich = append(res, "——————"), true
			continue
		}
		indent := ""
		if m := reBullet.FindStringSubmatch(l); m != nil {
			indent, l, rich = m[1]+"• ", m[2], true
		}
		t, r := inlineHTML(l, 0)
		res, rich = append(res, indent+t), rich || r
	}
	return strings.Join(res, "\n"), rich
}

var inlineMarks = []struct{ md, tag string }{
	{"**", "b"}, {"__", "b"}, {"~~", "s"}, {"||", "tg-spoiler"}, {"*", "i"}, {"_", "i"},
}

// inlineHTML renders one line's inline Markdown.
func inlineHTML(s string, depth int) (out string, rich bool) {
	var b strings.Builder
	plain := 0
	flush := func(to int) { b.WriteString(html.EscapeString(s[plain:to])) }
scan:
	for i := 0; i < len(s); {
		switch s[i] {
		case '\\':
			if i+1 < len(s) && strings.IndexByte("\\`*_{}[]()#+-.!|~>", s[i+1]) >= 0 {
				flush(i)
				plain, rich = i+1, true
				i += 2
				continue
			}
		case '`':
			n := 1
			for i+n < len(s) && s[i+n] == '`' {
				n++
			}
			tick := s[i : i+n]
			if end := strings.Index(s[i+n:], tick); end > 0 {
				flush(i)
				b.WriteString("<code>" + html.EscapeString(s[i+n:i+n+end]) + "</code>")
				i += 2*n + end
				plain, rich = i, true
				continue
			}
			i += n
			continue
		case '[':
			if text, href, n := inlineLink(s[i:]); n > 0 && depth < 8 {
				flush(i)
				t, _ := inlineHTML(text, depth+1)
				b.WriteString(`<a href="` + html.EscapeString(href) + `">` + t + "</a>")
				i += n
				plain, rich = i, true
				continue
			}
		case '*', '_', '~', '|':
			for _, m := range inlineMarks {
				if !strings.HasPrefix(s[i:], m.md) {
					continue
				}
				from := i + len(m.md)
				end := closingMark(s, i, m.md)
				if end < 0 || depth >= 8 {
					if len(m.md) == 2 {
						i += 2
						continue scan
					}
					break
				}
				flush(i)
				t, _ := inlineHTML(s[from:end], depth+1)
				b.WriteString("<" + m.tag + ">" + t + "</" + m.tag + ">")
				i = end + len(m.md)
				plain, rich = i, true
				continue scan
			}
		}
		i++
	}
	flush(len(s))
	return b.String(), rich
}

// closingMark finds where the mark opened at i closes, or -1. Underscores
// inside words (snake_case) are no marks.
func closingMark(s string, i int, mark string) int {
	from := i + len(mark)
	if from >= len(s) || s[from] == ' ' {
		return -1
	}
	if mark[0] == '_' && i > 0 && isWordByte(s[i-1]) {
		return -1
	}
	for j := from + 1; j+len(mark) <= len(s); j++ {
		if s[j] == '`' {
			if k := strings.IndexByte(s[j+1:], '`'); k >= 0 {
				j += k + 1
				continue
			}
		}
		if !strings.HasPrefix(s[j:], mark) || s[j-1] == ' ' || s[j-1] == '\\' {
			continue
		}
		after := j + len(mark)
		if len(mark) == 1 && after < len(s) && s[after] == mark[0] {
			j++ // a double mark, not two single ones
			continue
		}
		if mark[0] == '_' && after < len(s) && (isWordByte(s[after]) ||
			s[after] == '.' && after+1 < len(s) && isWordByte(s[after+1])) { // __init__.py
			continue
		}
		return j
	}
	return -1
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// inlineLink reads "[text](url)" at the start of s; n is its length, 0 when
// it is none that Telegram opens.
func inlineLink(s string) (text, href string, n int) {
	mid := strings.Index(s, "](")
	if mid < 2 {
		return "", "", 0
	}
	depth, end := 0, -1
	for i := mid + 2; i < len(s); i++ {
		if s[i] == '(' {
			depth++
		} else if s[i] == ')' {
			if depth == 0 {
				end = i
				break
			}
			depth--
		}
	}
	if end < 0 {
		return "", "", 0
	}
	href = strings.TrimSpace(s[mid+2 : end])
	u, err := url.Parse(href)
	if err != nil {
		return "", "", 0
	}
	switch u.Scheme {
	case "http", "https", "tg", "mailto":
		return s[1:mid], href, end + 1
	}
	return "", "", 0
}
