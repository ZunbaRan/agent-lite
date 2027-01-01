package shell

import (
	"html"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Node shapes of a flowchart. Shapes the native renderer has no outline of
// its own for map to the nearest of these.
const (
	mermaidRect    = "rect"    // [text]
	mermaidRounded = "rounded" // (text)
	mermaidStadium = "stadium" // ([text]) and ((text))
	mermaidDiamond = "diamond" // {text}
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
	w, h      float32
}

type mermaidNode struct {
	id    string
	label string // plain text; "\n" separates explicit lines
	shape string
	lines []string // label as wrapped by the layout
	col   int      // position in the rank
	row   int      // rank
	x, y  float32
	w, h  float32
}

type mermaidPoint struct{ x, y float32 }

type mermaidEdge struct {
	from   string
	to     string
	label  string
	dashed bool
	noHead bool // --- and friends: a line without an arrow

	// Set by the layout. Canvas and SVG both draw exactly these.
	pts    []mermaidPoint
	lines  []string
	lx, ly float32 // the label's box
	lw, lh float32
}

const mermaidMaxNodes = 64

var (
	mermaidBreakRE    = regexp.MustCompile(`(?i)(?:<|&lt;)\s*br\s*/?\s*(?:>|&gt;)`)
	mermaidTagRE      = regexp.MustCompile(`(?i)</?(?:b|i|u|s|em|strong|code|small|sub|sup|span|font|div|p)(?:\s[^<>]*)?>`)
	mermaidHashNumRE  = regexp.MustCompile(`#(\d{1,7});`)
	mermaidHashNameRE = regexp.MustCompile(`#([A-Za-z]{2,8});`)
)

// mermaidLabel turns a label as written in the source into plain text:
// quotes dropped, <br/> and \n as line breaks, entities decoded.
func mermaidLabel(raw string) string {
	t := strings.TrimSpace(raw)
	if len(t) >= 2 && t[0] == '"' && t[len(t)-1] == '"' {
		t = strings.TrimSpace(t[1 : len(t)-1])
	}
	if len(t) >= 2 && t[0] == '`' && t[len(t)-1] == '`' { // "`markdown string`"
		t = strings.ReplaceAll(t[1:len(t)-1], "**", "")
	}
	t = mermaidBreakRE.ReplaceAllString(t, "\n")
	t = strings.ReplaceAll(t, `\n`, "\n")
	t = mermaidTagRE.ReplaceAllString(t, "")
	t = mermaidHashNumRE.ReplaceAllString(t, "&#$1;")
	t = mermaidHashNameRE.ReplaceAllString(t, "&$1;")
	t = html.UnescapeString(t)
	lines := strings.Split(t, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}

// ensureNode adds the node id, or completes it when an earlier edge only
// named it. label is plain text already; empty means "as the id".
func (g *mermaidGraph) ensureNode(id, label, shape string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if shape == "" {
		shape = mermaidRect
	}
	if i, ok := g.nodeIdx[id]; ok {
		if n := &g.nodes[i]; label != "" && n.label == id {
			n.label, n.shape = label, shape
		}
		return id
	}
	if label == "" {
		label = id
	}
	g.nodeIdx[id] = len(g.nodes)
	g.nodes = append(g.nodes, mermaidNode{id: id, label: label, shape: shape})
	return id
}

func mermaidASCIILower(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

func mermaidHasPrefixFoldASCII(s, prefixLower string) bool {
	if len(s) < len(prefixLower) {
		return false
	}
	for i := 0; i < len(prefixLower); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != prefixLower[i] {
			return false
		}
	}
	return true
}

func mermaidCutPrefixFoldASCII(s, prefixLower string) (string, bool) {
	if !mermaidHasPrefixFoldASCII(s, prefixLower) {
		return s, false
	}
	return s[len(prefixLower):], true
}

func mermaidIndexFoldASCII(s, needleLower string) int {
	m := len(needleLower)
	if m == 0 {
		return 0
	}
	n := len(s)
	if n < m {
		return -1
	}
	first := needleLower[0]
	limit := n - m
	for i := 0; i <= limit; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != first {
			continue
		}
		match := true
		for j := 1; j < m; j++ {
			hc := s[i+j]
			if hc >= 'A' && hc <= 'Z' {
				hc += 'a' - 'A'
			}
			if hc != needleLower[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func parseMermaidGraph(raw string) (*mermaidGraph, bool) {
	g := &mermaidGraph{kind: "flow", direction: "TD", nodeIdx: map[string]int{}}
	headerSeen, state, classMode, erMode, inNote, inClassBody := false, false, false, false, false, ""
	groups := map[string]string{} // subgraph id -> title
	for _, l := range mermaidStatements(raw) {
		if !headerSeen {
			headerSeen = true
			rawWord, rest := l, ""
			if i := strings.IndexAny(l, " \t"); i > 0 {
				rawWord, rest = l[:i], strings.TrimSpace(l[i:])
			}
			word := mermaidASCIILower(rawWord)
			switch {
			case word == "flowchart" || word == "graph":
				dir, more := rest, ""
				if i := strings.IndexAny(rest, " \t"); i > 0 {
					dir, more = rest[:i], strings.TrimSpace(rest[i:])
				}
				switch strings.ToUpper(dir) {
				case "LR", "RL":
					g.direction = "LR"
				}
				if more != "" {
					g.parseFlowStatement(more)
				}
			case strings.HasPrefix(word, "sequencediagram"):
				g.kind, g.direction = "sequence", "LR"
			case strings.HasPrefix(word, "statediagram"):
				state = true
			case strings.HasPrefix(word, "classdiagram"):
				classMode = true
			case strings.HasPrefix(word, "erdiagram"):
				erMode = true
			default:
				return nil, false
			}
			continue
		}
		if g.kind == "sequence" {
			g.parseSequenceStatement(l)
			continue
		}
		if classMode {
			g.parseClassStatement(l, &inClassBody)
			continue
		}
		if erMode {
			g.parseERStatement(l, &inClassBody)
			continue
		}
		if state {
			switch {
			case inNote:
				inNote = mermaidASCIILower(l) != "end note"
				continue
			case mermaidHasPrefixFoldASCII(l, "note "):
				inNote = !strings.Contains(l, ":")
				continue
			}
			g.parseStateStatement(l)
			continue
		}
		rawWord, afterWord := l, ""
		if i := strings.IndexAny(l, " \t"); i > 0 {
			rawWord, afterWord = l[:i], strings.TrimSpace(l[i:])
		}
		word := mermaidASCIILower(rawWord)
		switch word {
		case "subgraph":
			var probe mermaidGraph
			probe.nodeIdx = map[string]int{}
			if id, _ := probe.parseFlowNode(afterWord, 0); id != "" {
				groups[id] = probe.nodes[0].label
			}
			continue
		case "end", "classdef", "class", "style", "linkstyle", "click", "direction", "acctitle", "accdescr", "acctitle:", "accdescr:":
			continue
		}
		g.parseFlowStatement(l)
	}
	// An edge may point at a whole subgraph: show that node by its title.
	for id, title := range groups {
		if i, ok := g.nodeIdx[id]; ok && g.nodes[i].label == id && title != "" {
			g.nodes[i].label = title
		}
	}
	if len(g.nodes) == 0 || len(g.nodes) > mermaidMaxNodes {
		return nil, false
	}
	layoutMermaidGraph(g)
	return g, true
}

// mermaidStatements splits the source into trimmed statements, one per line
// or `;`, without comments. A quoted label may run over several lines.
func mermaidStatements(raw string) []string {
	var out []string
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		if l == "" || strings.HasPrefix(l, "%%") {
			continue
		}
		if strings.Count(l, `"`)%2 == 1 {
			for j := i + 1; j < len(lines) && j <= i+6; j++ {
				if n := strings.Count(lines[j], `"`); n > 0 {
					if n%2 == 1 {
						for _, more := range lines[i+1 : j+1] {
							l += "\n" + strings.TrimSpace(more)
						}
						i = j
					}
					break
				}
			}
		}
		// Split at `;` outside labels. "#quot;" style entities sit inside them.
		depth, quoted, from := 0, false, 0
		for k := 0; k < len(l); k++ {
			switch c := l[k]; {
			case c == '"':
				quoted = !quoted
			case quoted:
			case c == '[' || c == '(' || c == '{':
				depth++
			case c == ']' || c == ')' || c == '}':
				depth = max(0, depth-1)
			case c == ';' && depth == 0:
				if k > 0 && mermaidEntityEnds(l[from:k+1]) {
					continue
				}
				if s := strings.TrimSpace(l[from:k]); s != "" {
					out = append(out, s)
				}
				from = k + 1
			}
		}
		if s := strings.TrimSpace(l[from:]); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// mermaidEntityEnds reports whether s ends in an entity such as &amp; or #35;.
func mermaidEntityEnds(s string) bool {
	i := strings.LastIndexAny(s, "&#")
	if i < 0 || len(s)-i < 4 || len(s)-i > 10 {
		return false
	}
	return !strings.ContainsAny(s[i+1:len(s)-1], " \t|\"<>-")
}

func mermaidSkipSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n') {
		i++
	}
	return i
}

// parseFlowStatement reads `A & B -->|x| C --> D`, adding nodes and edges.
func (g *mermaidGraph) parseFlowStatement(s string) {
	left, i := g.parseFlowGroup(s, 0)
	for len(left) > 0 {
		link, next, ok := parseMermaidLink(s, mermaidSkipSpace(s, i))
		if !ok {
			return
		}
		right, end := g.parseFlowGroup(s, next)
		if len(right) == 0 {
			return
		}
		for _, a := range left {
			for _, b := range right {
				e := link
				e.from, e.to = a, b
				g.edges = append(g.edges, e)
			}
		}
		left, i = right, end
	}
}

func (g *mermaidGraph) parseFlowGroup(s string, i int) (ids []string, next int) {
	for {
		id, n := g.parseFlowNode(s, i)
		if id == "" {
			return ids, i
		}
		ids, i = append(ids, id), n
		if j := mermaidSkipSpace(s, i); j < len(s) && s[j] == '&' {
			i = j + 1
			continue
		}
		return ids, i
	}
}

// parseFlowNode reads one node at s[i:]: an id with an optional shape.
func (g *mermaidGraph) parseFlowNode(s string, i int) (id string, next int) {
	i = mermaidSkipSpace(s, i)
	start := i
	if i < len(s) && s[i] == '"' { // a bare quoted name
		if q := strings.IndexByte(s[i+1:], '"'); q >= 0 {
			name := mermaidLabel(s[i : i+q+2])
			return g.ensureNode(name, name, ""), i + q + 2
		}
	}
	for i < len(s) {
		c := s[i]
		if strings.IndexByte(" \t\n&|;[](){}<>\"", c) >= 0 || strings.HasPrefix(s[i:], ":::") || mermaidLinkStarts(s, i) {
			break
		}
		_, n := utf8.DecodeRuneInString(s[i:])
		i += n
	}
	if i == start {
		return "", start
	}
	id = s[start:i]
	// Some writers leave a space between the id and its bracket.
	at := i
	if j := mermaidSkipSpace(s, i); j < len(s) && strings.IndexByte("[({", s[j]) >= 0 {
		at = j
	}
	label, shape := "", ""
	if inner, end, ok := mermaidBracket(s, at); ok {
		label, shape = mermaidShape(s[at], inner)
		i = end
	}
	if strings.HasPrefix(s[i:], ":::") {
		for i < len(s) && s[i] != ' ' && s[i] != '\t' && s[i] != '&' {
			i++
		}
	}
	return g.ensureNode(id, label, shape), i
}

// mermaidBracket returns what the bracket opening at s[i] holds, and where
// the text after it starts. Brackets and arrows in a quoted label are text.
func mermaidBracket(s string, i int) (inner string, next int, ok bool) {
	if i >= len(s) {
		return "", i, false
	}
	open, shut := s[i], byte(0)
	switch open {
	case '[', '>':
		shut = ']'
	case '(':
		shut = ')'
	case '{':
		shut = '}'
	default:
		return "", i, false
	}
	depth := 1
	atStart := true // a quote opens a label only right after the brackets
	for j := i + 1; j < len(s); j++ {
		c := s[j]
		if c == '"' && atStart {
			// Up to the quote that the closing bracket follows, so that a stray
			// quote inside the label does not end it.
			end := -1
			for q := j + 1; q < len(s); q++ {
				if s[q] != '"' {
					continue
				}
				if k := mermaidSkipSpace(s, q+1); k < len(s) && strings.IndexByte("])}/\\", s[k]) >= 0 {
					end = q
					break
				}
			}
			if end < 0 {
				return "", i, false
			}
			j, atStart = end, false
			continue
		}
		switch {
		case c == shut:
			if depth--; depth == 0 {
				return s[i+1 : j], j + 1, true
			}
		case c == open:
			depth++
		}
		if strings.IndexByte(" \t[({/\\", c) < 0 {
			atStart = false
		}
	}
	return "", i, false
}

// mermaidShape names the shape of a bracket and cleans the label in it.
func mermaidShape(open byte, inner string) (label, shape string) {
	t := strings.TrimSpace(inner)
	wrapped := func(o, c byte) bool {
		if len(t) < 2 || t[0] != o {
			return false
		}
		_, end, ok := mermaidBracket(t, 0)
		return ok && end == len(t) && t[len(t)-1] == c
	}
	shape = mermaidRect
	switch open {
	case '[':
		switch {
		case wrapped('(', ')'): // database
			t, shape = t[1:len(t)-1], mermaidRounded
		case wrapped('[', ']'): // subroutine
			t = t[1 : len(t)-1]
		case len(t) > 2 && strings.IndexByte(`/\`, t[0]) >= 0 && strings.IndexByte(`/\`, t[len(t)-1]) >= 0:
			t = t[1 : len(t)-1]
		}
	case '(':
		shape = mermaidRounded
		if wrapped('[', ']') {
			t, shape = t[1:len(t)-1], mermaidStadium
		} else {
			for wrapped('(', ')') { // circle and double circle
				t, shape = strings.TrimSpace(t[1:len(t)-1]), mermaidStadium
			}
		}
	case '{':
		shape = mermaidDiamond
		if wrapped('{', '}') { // hexagon
			t, shape = t[1:len(t)-1], mermaidRounded
		}
	}
	return mermaidLabel(t), shape
}

func mermaidLinkStarts(s string, i int) bool {
	r := s[i:]
	if strings.HasPrefix(r, "<") {
		r = r[1:]
	}
	return strings.HasPrefix(r, "--") || strings.HasPrefix(r, "==") || strings.HasPrefix(r, "-.") || strings.HasPrefix(r, "~~~")
}

func mermaidRun(s string, i int, c byte) int {
	n := 0
	for i+n < len(s) && s[i+n] == c {
		n++
	}
	return n
}

// mermaidLinkHead reads the head after a link's line: `>`, or `x`/`o` where
// they cannot start the next id. It returns whether there was one.
func mermaidLinkHead(s string, i int) (next int, ok bool) {
	if i >= len(s) {
		return i, false
	}
	if s[i] == '>' {
		return i + 1, true
	}
	if (s[i] == 'x' || s[i] == 'o') && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '|') {
		return i + 1, true
	}
	return i, false
}

// parseMermaidLink reads a link at s[i:], in any of the forms `-->`, `---`,
// `==>`, `-.->`, `-->|text|`, `-- text -->`, `== text ==>`, `-. text .->`.
func parseMermaidLink(s string, i int) (e mermaidEdge, next int, ok bool) {
	if i >= len(s) || !mermaidLinkStarts(s, i) {
		return e, i, false
	}
	if s[i] == '<' {
		i++
	}
	text := -1 // where the text of a `-- text -->` starts
	switch {
	case s[i] == '~':
		i += mermaidRun(s, i, '~')
		e.noHead, e.dashed = true, true
	case s[i] == '=' || strings.HasPrefix(s[i:], "--"):
		c := s[i]
		n := mermaidRun(s, i, c)
		i += n
		if j, head := mermaidLinkHead(s, i); head {
			i = j
		} else if n >= 3 {
			e.noHead = true
		} else {
			text = i
			// Its end is the next run of the line outside quotes.
			end, stop := mermaidLinkTextEnd(s, i, func(k int) (int, bool) {
				m := mermaidRun(s, k, c)
				if m < 2 {
					return k, false
				}
				j, head := mermaidLinkHead(s, k+m)
				e.noHead = !head
				return j, head || m >= 3
			})
			if stop < 0 {
				return e, i, false
			}
			e.label, i = mermaidLabel(s[text:end]), stop
		}
	default: // -.
		e.dashed = true
		i++
		i += mermaidRun(s, i, '.')
		if i < len(s) && s[i] == '-' {
			j, head := mermaidLinkHead(s, i+1)
			e.noHead, i = !head, j
		} else {
			text = i
			end, stop := mermaidLinkTextEnd(s, i, func(k int) (int, bool) {
				m := mermaidRun(s, k, '.')
				if m == 0 || k+m >= len(s) || s[k+m] != '-' {
					return k, false
				}
				j, head := mermaidLinkHead(s, k+m+1)
				e.noHead = !head
				return j, true
			})
			if stop < 0 {
				return e, i, false
			}
			e.label, i = mermaidLabel(s[text:end]), stop
		}
	}
	if j := mermaidSkipSpace(s, i); j < len(s) && s[j] == '|' {
		for k, quoted := j+1, false; k < len(s); k++ {
			if s[k] == '"' {
				quoted = !quoted
			}
			if s[k] == '|' && !quoted {
				e.label, i = mermaidLabel(s[j+1:k]), k+1
				break
			}
		}
	}
	return e, i, true
}

func mermaidLinkTextEnd(s string, i int, closes func(k int) (next int, ok bool)) (end, next int) {
	quoted := false
	for k := i; k < len(s); k++ {
		if s[k] == '"' {
			quoted = !quoted
		}
		if quoted {
			continue
		}
		if n, ok := closes(k); ok {
			return k, n
		}
	}
	return i, -1
}

// parseStateStatement reads a line of a stateDiagram. Its [*] is the start
// where it is left from and the end where it is entered.
func (g *mermaidGraph) parseStateStatement(l string) {
	name := func(t string, target bool) string {
		t = strings.TrimSpace(t)
		if i := strings.Index(t, ":::"); i > 0 {
			t = t[:i]
		}
		if t != "[*]" {
			return g.ensureNode(strings.Trim(t, `"`), "", mermaidRounded)
		}
		if target {
			return g.ensureNode("[*]end", "◎", mermaidStadium)
		}
		return g.ensureNode("[*]", "●", mermaidStadium)
	}
	if i := strings.Index(l, "-->"); i > 0 {
		to, label := l[i+3:], ""
		if c := strings.IndexByte(strings.ReplaceAll(to, ":::", "   "), ':'); c > 0 {
			to, label = to[:c], mermaidLabel(to[c+1:])
		}
		a, b := name(l[:i], false), name(to, true)
		if a != "" && b != "" {
			g.edges = append(g.edges, mermaidEdge{from: a, to: b, label: label})
		}
		return
	}
	if rest, ok := mermaidCutPrefixFoldASCII(l, "state "); ok {
		rest = strings.TrimSpace(strings.TrimSuffix(rest, "{"))
		if as := mermaidIndexFoldASCII(rest, " as "); as > 0 {
			g.ensureNode(rest[as+4:], mermaidLabel(rest[:as]), mermaidRounded)
		}
		return
	}
	if c := strings.IndexByte(l, ':'); c > 0 && !strings.ContainsAny(strings.TrimSpace(l[:c]), " \t") {
		g.ensureNode(l[:c], mermaidLabel(l[c+1:]), mermaidRounded)
		return
	}
	if !strings.ContainsAny(l, " \t{}:-") {
		g.ensureNode(l, "", mermaidRounded)
	}
}

func (g *mermaidGraph) parseSequenceStatement(l string) {
	rawWord, rest := l, ""
	if i := strings.IndexAny(l, " \t"); i > 0 {
		rawWord, rest = l[:i], strings.TrimSpace(l[i:])
	}
	word := mermaidASCIILower(rawWord)
	switch word {
	case "participant", "actor":
		if as := mermaidIndexFoldASCII(rest, " as "); as > 0 {
			g.ensureNode(rest[:as], mermaidLabel(rest[as+4:]), "")
		} else if rest != "" {
			g.ensureNode(rest, mermaidLabel(rest), "")
		}
		return
	case "note", "loop", "alt", "else", "opt", "par", "and", "rect", "end", "box", "break", "critical", "option",
		"activate", "deactivate", "autonumber", "create", "destroy", "title", "title:":
		return
	}
	// The arrow is the first one of the line: a message may contain others.
	at, arrow := -1, ""
	for _, a := range []string{"-->>", "--x", "--)", "-->", "->>", "-x", "-)", "->"} {
		if i := strings.Index(l, a); i > 0 && (at < 0 || i < at) {
			at, arrow = i, a
		}
	}
	if at < 0 {
		return
	}
	to, msg := l[at+len(arrow):], ""
	if c := strings.IndexByte(to, ':'); c > 0 {
		to, msg = to[:c], mermaidLabel(to[c+1:])
	}
	to = strings.TrimLeft(strings.TrimSpace(to), "+-") // activation marks
	a, b := g.ensureNode(l[:at], "", ""), g.ensureNode(to, "", "")
	if a != "" && b != "" {
		g.edges = append(g.edges, mermaidEdge{from: a, to: b, label: msg, dashed: strings.HasPrefix(arrow, "--")})
	}
}

func (g *mermaidGraph) appendMemberLine(id, member string) {
	i, ok := g.nodeIdx[id]
	if !ok {
		return
	}
	m := strings.TrimSpace(member)
	if m == "" || strings.HasPrefix(m, "<<") {
		return
	}
	lines := strings.Split(g.nodes[i].label, "\n")
	if len(lines) >= 6 {
		return
	}
	g.nodes[i].label += "\n" + m
}

func (g *mermaidGraph) parseClassStatement(l string, inBody *string) {
	if *inBody != "" {
		if strings.HasPrefix(l, "}") {
			*inBody = ""
			return
		}
		g.appendMemberLine(*inBody, l)
		return
	}
	if mermaidHasPrefixFoldASCII(l, "direction ") {
		dir := strings.ToUpper(strings.TrimSpace(l[len("direction "):]))
		if dir == "LR" || dir == "RL" {
			g.direction = "LR"
		}
		return
	}
	if mermaidHasPrefixFoldASCII(l, "note ") || mermaidHasPrefixFoldASCII(l, "namespace ") || l == "}" {
		return
	}
	if rest, ok := mermaidCutPrefixFoldASCII(l, "class "); ok {
		openBrace := strings.HasSuffix(rest, "{")
		rest = strings.TrimSpace(strings.TrimSuffix(rest, "{"))
		id, _ := g.parseFlowNode(rest, 0)
		if id != "" && openBrace {
			*inBody = id
		}
		return
	}
	if idx := strings.IndexByte(l, ':'); idx > 0 && !strings.ContainsAny(l[:idx], " -.<>*o|") {
		id := g.ensureNode(strings.TrimSpace(l[:idx]), "", mermaidRect)
		g.appendMemberLine(id, l[idx+1:])
		return
	}
	for _, rel := range []string{"<|--", "*--", "o--", "<--", "-->", "..|>", "<|..", "..>", "<..", "--*", "--o", "--|>", "--", ".."} {
		if pos := strings.Index(l, rel); pos > 0 {
			left := strings.TrimSpace(l[:pos])
			rightAndLbl := strings.TrimSpace(l[pos+len(rel):])
			lbl := ""
			if c := strings.IndexByte(rightAndLbl, ':'); c > 0 {
				lbl = mermaidLabel(rightAndLbl[c+1:])
				rightAndLbl = strings.TrimSpace(rightAndLbl[:c])
			}
			// Strip optional multiplicity quotes like `"1" B` or `A "1"`
			left = strings.TrimSpace(strings.TrimRight(left, `"0123456789.*n `))
			if strings.HasPrefix(rightAndLbl, `"`) {
				if q := strings.IndexByte(rightAndLbl[1:], '"'); q >= 0 {
					rightAndLbl = strings.TrimSpace(rightAndLbl[q+2:])
				}
			}
			a, b := g.ensureNode(left, "", mermaidRect), g.ensureNode(rightAndLbl, "", mermaidRect)
			if a != "" && b != "" {
				from, to := a, b
				if strings.HasPrefix(rel, "<") {
					from, to = b, a
				}
				g.edges = append(g.edges, mermaidEdge{
					from:   from,
					to:     to,
					label:  lbl,
					dashed: strings.Contains(rel, ".."),
					noHead: rel == "--" || rel == "..",
				})
			}
			return
		}
	}
}

func (g *mermaidGraph) parseERStatement(l string, inBody *string) {
	if *inBody != "" {
		if strings.HasPrefix(l, "}") {
			*inBody = ""
			return
		}
		g.appendMemberLine(*inBody, l)
		return
	}
	if strings.HasSuffix(l, "{") && !strings.Contains(l, "--") && !strings.Contains(l, "..") {
		name := strings.TrimSpace(strings.TrimSuffix(l, "{"))
		name = strings.Trim(name, `"`)
		if name != "" {
			id := g.ensureNode(name, name, mermaidRect)
			*inBody = id
		}
		return
	}
	// ER cardinality connectors such as ||--o{, }|..|{, ||--||
	for i := 1; i < len(l)-3; i++ {
		if (l[i] == '-' && l[i+1] == '-') || (l[i] == '.' && l[i+1] == '.') {
			lEnd := i
			for lEnd > 0 && strings.ContainsRune("|o}{", rune(l[lEnd-1])) {
				lEnd--
			}
			rStart := i + 2
			for rStart < len(l) && strings.ContainsRune("|o}{", rune(l[rStart])) {
				rStart++
			}
			left := strings.Trim(strings.TrimSpace(l[:lEnd]), `"`)
			rest := strings.TrimSpace(l[rStart:])
			lbl := ""
			if c := strings.IndexByte(rest, ':'); c > 0 {
				lbl = mermaidLabel(rest[c+1:])
				rest = strings.TrimSpace(rest[:c])
			}
			right := strings.Trim(rest, `"`)
			if left != "" && right != "" {
				a, b := g.ensureNode(left, left, mermaidRect), g.ensureNode(right, right, mermaidRect)
				g.edges = append(g.edges, mermaidEdge{
					from:   a,
					to:     b,
					label:  lbl,
					dashed: l[i] == '.',
				})
				return
			}
		}
	}
}
