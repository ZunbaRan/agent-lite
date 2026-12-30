package mathtex

import (
	"strings"
	"unicode"
)

const maxParseDepth = 64

// Parse parses a TeX mathematical expression into an AST Node.
// It is completely panic-free and tolerates truncated streaming prefixes,
// unclosed groups/environments, and unknown commands.
func Parse(tex string) (*Node, error) {
	cleaned := stripOuterMathDelims(tex)
	p := &texParser{src: []rune(cleaned)}
	root := p.parseRow(0, false, false)
	if root == nil {
		root = &Node{Kind: NodeRow}
	}
	return root, nil
}

func stripOuterMathDelims(s string) string {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "$$") && strings.HasSuffix(t, "$$") && len(t) >= 4 {
		return strings.TrimSpace(t[2 : len(t)-2])
	}
	if strings.HasPrefix(t, `\[`) && strings.HasSuffix(t, `\]`) && len(t) >= 4 {
		return strings.TrimSpace(t[2 : len(t)-2])
	}
	if strings.HasPrefix(t, `\(`) && strings.HasSuffix(t, `\)`) && len(t) >= 4 {
		return strings.TrimSpace(t[2 : len(t)-2])
	}
	if strings.HasPrefix(t, "$") && strings.HasSuffix(t, "$") && len(t) >= 2 {
		inner := t[1 : len(t)-1]
		if !strings.Contains(inner, "$") {
			return strings.TrimSpace(inner)
		}
	}
	return t
}

type texParser struct {
	src []rune
	pos int
}

func (p *texParser) eof() bool {
	return p.pos >= len(p.src)
}

func (p *texParser) peek() rune {
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *texParser) next() rune {
	if p.pos >= len(p.src) {
		return 0
	}
	r := p.src[p.pos]
	p.pos++
	return r
}

func (p *texParser) skipSpacesAndComments() {
	for !p.eof() {
		r := p.peek()
		if unicode.IsSpace(r) {
			p.pos++
			continue
		}
		if r == '%' {
			for !p.eof() && p.next() != '\n' {
			}
			continue
		}
		break
	}
}

// parseRow parses a horizontal sequence until EOF, '}', or \right (when stopAtRight is true).
func (p *texParser) parseRow(depth int, stopAtBrace, stopAtRight bool) *Node {
	if depth > maxParseDepth {
		return &Node{Kind: NodeRow}
	}
	var items []*Node
	for {
		p.skipSpacesAndComments()
		if p.eof() {
			break
		}
		r := p.peek()
		if r == '}' {
			if stopAtBrace {
				p.pos++
				break
			}
			// Unmatched closing brace at top-level: skip safely without stalling.
			p.pos++
			continue
		}
		if stopAtRight && p.lookingAtCommand("right") {
			break
		}

		// Scripts or primes attach to the previous atom (or an implicit empty base).
		if r == '^' || r == '_' || r == '\'' {
			var base *Node
			if len(items) > 0 {
				base = items[len(items)-1]
				items = items[:len(items)-1]
			} else {
				base = &Node{Kind: NodeRow}
			}
			items = append(items, p.parseScripts(base, depth+1))
			continue
		}

		beforePos := p.pos
		atom := p.parseAtom(depth + 1)
		if atom == nil {
			if p.pos == beforePos && !p.eof() {
				p.pos++
			}
			continue
		}

		// Check if followed immediately by \limits, \nolimits, ^, _, or '.
		atom = p.maybeAttachModifiersAndScripts(atom, depth+1)
		items = append(items, atom)
	}
	if len(items) == 1 {
		return items[0]
	}
	return &Node{Kind: NodeRow, Children: items}
}

func (p *texParser) lookingAtCommand(name string) bool {
	if p.pos >= len(p.src) || p.src[p.pos] != '\\' {
		return false
	}
	i := p.pos + 1
	end := i + len(name)
	if end > len(p.src) {
		return false
	}
	for k := 0; k < len(name); k++ {
		if p.src[i+k] != rune(name[k]) {
			return false
		}
	}
	if end < len(p.src) && isASCIIAlpha(p.src[end]) {
		return false
	}
	return true
}

func isASCIIAlpha(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func (p *texParser) maybeAttachModifiersAndScripts(base *Node, depth int) *Node {
	if depth > maxParseDepth {
		return base
	}
	limitMode := LimitAuto
	for {
		p.skipSpacesAndComments()
		if p.lookingAtCommand("limits") {
			p.pos += len(`\limits`)
			limitMode = LimitAboveBelow
			continue
		}
		if p.lookingAtCommand("nolimits") {
			p.pos += len(`\nolimits`)
			limitMode = LimitSide
			continue
		}
		break
	}
	p.skipSpacesAndComments()
	if !p.eof() && (p.peek() == '^' || p.peek() == '_' || p.peek() == '\'') {
		sc := p.parseScripts(base, depth+1)
		if limitMode != LimitAuto && sc.Kind == NodeScripts {
			sc.Limits = limitMode
		}
		return sc
	}
	if limitMode != LimitAuto {
		return &Node{Kind: NodeScripts, Base: base, Limits: limitMode}
	}
	return base
}

func (p *texParser) parseScripts(base *Node, depth int) *Node {
	var sc *Node
	if base != nil && base.Kind == NodeScripts {
		sc = base
	} else {
		sc = &Node{Kind: NodeScripts, Base: base}
	}
	for {
		p.skipSpacesAndComments()
		if p.eof() {
			break
		}
		if p.lookingAtCommand("limits") {
			p.pos += len(`\limits`)
			sc.Limits = LimitAboveBelow
			continue
		}
		if p.lookingAtCommand("nolimits") {
			p.pos += len(`\nolimits`)
			sc.Limits = LimitSide
			continue
		}
		r := p.peek()
		if r == '\'' {
			primes := 0
			for !p.eof() && p.peek() == '\'' {
				p.pos++
				primes++
			}
			glyph := strings.Repeat("′", primes)
			switch primes {
			case 2:
				glyph = "″"
			case 3:
				glyph = "‴"
			}
			primeNode := &Node{Kind: NodeSymbol, Text: glyph, Class: AtomOrd, ForceUpright: true}
			sc.Sup = appendToNode(sc.Sup, primeNode)
			continue
		}
		if r == '^' {
			p.pos++
			arg := p.parseRequiredArg(depth + 1)
			sc.Sup = appendToNode(sc.Sup, arg)
			continue
		}
		if r == '_' {
			p.pos++
			arg := p.parseRequiredArg(depth + 1)
			sc.Sub = appendToNode(sc.Sub, arg)
			continue
		}
		break
	}
	return sc
}

func appendToNode(existing, extra *Node) *Node {
	if existing == nil {
		return extra
	}
	if extra == nil {
		return existing
	}
	if existing.Kind == NodeRow {
		existing.Children = append(existing.Children, extra)
		return existing
	}
	return &Node{Kind: NodeRow, Children: []*Node{existing, extra}}
}

// parseRequiredArg parses a TeX macro argument: either a {group} or a single token.
func (p *texParser) parseRequiredArg(depth int) *Node {
	p.skipSpacesAndComments()
	if p.eof() || p.peek() == '}' {
		return &Node{Kind: NodeRow}
	}
	if depth > maxParseDepth {
		if p.peek() == '{' {
			_ = p.parseRawBraceText()
		} else {
			p.pos++
		}
		return &Node{Kind: NodeRow}
	}
	if p.peek() == '{' {
		p.pos++
		return p.parseRow(depth+1, true, false)
	}
	beforePos := p.pos
	atom := p.parseAtom(depth + 1)
	if atom == nil {
		if p.pos == beforePos && !p.eof() {
			p.pos++
		}
		return &Node{Kind: NodeRow}
	}
	return atom
}

// parseOptionalBracketArg parses an optional [...] argument like \sqrt[n]{x}.
func (p *texParser) parseOptionalBracketArg(depth int) *Node {
	if depth > maxParseDepth {
		return nil
	}
	p.skipSpacesAndComments()
	if p.eof() || p.peek() != '[' {
		return nil
	}
	p.pos++ // consume '['
	start := p.pos
	braceDepth := 0
	for !p.eof() {
		r := p.src[p.pos]
		if r == '\\' {
			p.pos += 2
			if p.pos > len(p.src) {
				p.pos = len(p.src)
			}
			continue
		}
		if r == '{' {
			braceDepth++
		} else if r == '}' && braceDepth > 0 {
			braceDepth--
		} else if r == ']' && braceDepth == 0 {
			inner := string(p.src[start:p.pos])
			p.pos++
			sub := &texParser{src: []rune(inner)}
			return sub.parseRow(depth+1, false, false)
		}
		p.pos++
	}
	// Unclosed '[' during streaming: parse whatever arrived so far.
	sub := &texParser{src: p.src[start:]}
	return sub.parseRow(depth+1, false, false)
}

// parseRawBraceText reads balanced {...} preserving spaces literally (for \text{...}, \begin{...}).
func (p *texParser) parseRawBraceText() string {
	p.skipSpacesAndComments()
	if p.eof() {
		return ""
	}
	if p.peek() != '{' {
		r := p.next()
		return string(r)
	}
	p.pos++ // consume '{'
	var b strings.Builder
	depth := 1
	for !p.eof() && depth > 0 {
		r := p.next()
		if r == '\\' && !p.eof() {
			next := p.next()
			switch next {
			case '{', '}', '%', '$', '&', '#', '_', ' ':
				b.WriteRune(next)
			default:
				b.WriteRune('\\')
				b.WriteRune(next)
			}
			continue
		}
		if r == '{' {
			depth++
			b.WriteRune(r)
		} else if r == '}' {
			depth--
			if depth > 0 {
				b.WriteRune(r)
			}
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (p *texParser) readCommandName() string {
	// Assumes initial '\' was already consumed.
	if p.eof() {
		return ""
	}
	first := p.peek()
	if !isASCIIAlpha(first) {
		p.pos++
		return string(first)
	}
	start := p.pos
	for !p.eof() && isASCIIAlpha(p.peek()) {
		p.pos++
	}
	return string(p.src[start:p.pos])
}

func (p *texParser) readDelimiterToken() string {
	p.skipSpacesAndComments()
	if p.eof() {
		return "."
	}
	if p.peek() == '\\' {
		p.pos++
		cmd := p.readCommandName()
		if cmd == "" {
			return "."
		}
		return normalizeDelimiter(`\` + cmd)
	}
	r := p.next()
	return normalizeDelimiter(string(r))
}

func (p *texParser) parseAtom(depth int) *Node {
	p.skipSpacesAndComments()
	if p.eof() {
		return nil
	}
	if depth > maxParseDepth {
		if p.peek() == '{' {
			raw := p.parseRawBraceText()
			return &Node{Kind: NodeSymbol, Text: raw, Class: AtomOrd, ForceUpright: true}
		}
		r := p.next()
		return &Node{Kind: NodeSymbol, Text: string(r), Class: AtomOrd, ForceUpright: true}
	}
	r := p.peek()
	switch r {
	case '{':
		p.pos++
		return p.parseRow(depth+1, true, false)
	case '&':
		p.pos++
		return &Node{Kind: NodeSpace, SpaceEm: 0.5}
	case '~':
		p.pos++
		return &Node{Kind: NodeSpace, SpaceEm: 0.33}
	case '\\':
		p.pos++
		return p.parseCommand(depth + 1)
	default:
		p.pos++
		// Combine contiguous ASCII digits into a single symbol token for clean shaping.
		if r >= '0' && r <= '9' {
			var num strings.Builder
			num.WriteRune(r)
			for !p.eof() {
				nr := p.peek()
				if nr >= '0' && nr <= '9' {
					num.WriteRune(p.next())
				} else if nr == '.' && p.pos+1 < len(p.src) && p.src[p.pos+1] >= '0' && p.src[p.pos+1] <= '9' {
					num.WriteRune(p.next())
				} else {
					break
				}
			}
			return &Node{Kind: NodeSymbol, Text: num.String(), Class: AtomOrd, ForceUpright: true}
		}
		glyph, class, upright := classifyRune(r)
		return &Node{Kind: NodeSymbol, Text: glyph, Class: class, ForceUpright: upright}
	}
}

func (p *texParser) parseCommand(depth int) *Node {
	cmd := p.readCommandName()
	if cmd == "" {
		// Trailing backslash in streaming prefix.
		return nil
	}

	// Linebreak "\\" outside matrix environment: treat as quad space.
	if cmd == `\` {
		_ = p.parseOptionalBracketArg(depth + 1)
		return &Node{Kind: NodeSpace, SpaceEm: 1.0}
	}

	// Explicit spacing commands (\, \: \; \! \ \quad \qquad).
	if em, ok := lookupSpace(cmd); ok {
		return &Node{Kind: NodeSpace, SpaceEm: em}
	}

	// Fractions and binomials.
	switch cmd {
	case "frac", "cfrac":
		num := p.parseRequiredArg(depth + 1)
		den := p.parseRequiredArg(depth + 1)
		mode := FracAuto
		if cmd == "cfrac" {
			mode = FracDisplay
		}
		return &Node{Kind: NodeFrac, Num: num, Den: den, HasBar: true, FracMode: mode}
	case "dfrac":
		num := p.parseRequiredArg(depth + 1)
		den := p.parseRequiredArg(depth + 1)
		return &Node{Kind: NodeFrac, Num: num, Den: den, HasBar: true, FracMode: FracDisplay}
	case "tfrac":
		num := p.parseRequiredArg(depth + 1)
		den := p.parseRequiredArg(depth + 1)
		return &Node{Kind: NodeFrac, Num: num, Den: den, HasBar: true, FracMode: FracText}
	case "binom", "dbinom", "tbinom":
		num := p.parseRequiredArg(depth + 1)
		den := p.parseRequiredArg(depth + 1)
		mode := FracAuto
		if cmd == "dbinom" {
			mode = FracDisplay
		} else if cmd == "tbinom" {
			mode = FracText
		}
		return &Node{
			Kind:       NodeFrac,
			Num:        num,
			Den:        den,
			HasBar:     false,
			FracMode:   mode,
			LeftDelim:  "(",
			RightDelim: ")",
		}
	case "sqrt":
		deg := p.parseOptionalBracketArg(depth + 1)
		rad := p.parseRequiredArg(depth + 1)
		return &Node{Kind: NodeSqrt, Degree: deg, Radicand: rad}
	case "left":
		leftDelim := p.readDelimiterToken()
		body := p.parseRow(depth+1, false, true)
		rightDelim := "."
		if p.lookingAtCommand("right") {
			p.pos += len(`\right`)
			rightDelim = p.readDelimiterToken()
		}
		return &Node{
			Kind:       NodeDelim,
			LeftDelim:  leftDelim,
			RightDelim: rightDelim,
			Base:       body,
		}
	case "middle":
		d := p.readDelimiterToken()
		return &Node{
			Kind:       NodeDelim,
			LeftDelim:  d,
			RightDelim: ".",
			DelimScale: 1.2,
			IsMiddle:   true,
			Class:      AtomRel,
		}
	case "right":
		// Unmatched \right at outer scope: render delimiter normally.
		d := p.readDelimiterToken()
		if d == "." {
			return nil
		}
		return &Node{Kind: NodeSymbol, Text: d, Class: AtomClose, ForceUpright: true}
	case "begin":
		env := strings.TrimSpace(p.parseRawBraceText())
		return p.parseEnvironment(env, depth+1)
	case "end":
		// Stray \end{...}: consume environment name safely.
		_ = p.parseRawBraceText()
		return nil
	case "operatorname":
		p.skipSpacesAndComments()
		star := false
		if !p.eof() && p.peek() == '*' {
			star = true
			p.pos++
		}
		name := p.parseRawBraceText()
		return &Node{
			Kind:            NodeSymbol,
			Text:            name,
			Class:           AtomOp,
			Font:            FontRoman,
			LimitsInDisplay: star,
			ForceUpright:    true,
		}
	case "pmod":
		arg := p.parseRequiredArg(depth + 1)
		return &Node{
			Kind: NodeRow,
			Children: []*Node{
				{Kind: NodeSpace, SpaceEm: 0.5},
				{Kind: NodeSymbol, Text: "(", Class: AtomOpen, ForceUpright: true},
				{Kind: NodeSymbol, Text: "mod", Class: AtomOp, ForceUpright: true},
				{Kind: NodeSpace, SpaceEm: 0.25},
				arg,
				{Kind: NodeSymbol, Text: ")", Class: AtomClose, ForceUpright: true},
			},
		}
	case "substack":
		body := p.parseRawGroupSource()
		rows := p.splitEnvGrid(body, depth+1)
		return &Node{Kind: NodeMatrix, Text: "substack", Rows: rows}
	case "overset", "stackrel":
		top := p.parseRequiredArg(depth + 1)
		base := p.parseRequiredArg(depth + 1)
		return &Node{Kind: NodeStack, Base: base, Sup: top, Class: AtomRel}
	case "underset":
		bot := p.parseRequiredArg(depth + 1)
		base := p.parseRequiredArg(depth + 1)
		return &Node{Kind: NodeStack, Base: base, Sub: bot, Class: AtomRel}
	case "phantom", "hphantom", "vphantom":
		body := p.parseRequiredArg(depth + 1)
		return &Node{Kind: NodePhantom, Base: body}
	case "color", " style":
		_ = p.parseRawBraceText()
		return nil
	case "textcolor", "colorbox":
		_ = p.parseRawBraceText()
		return p.parseRequiredArg(depth + 1)
	case "boxed", "cancel":
		return p.parseRequiredArg(depth + 1)
	case "displaystyle":
		return &Node{Kind: NodeStyleSwitch, DisplaySwitch: true}
	case "textstyle", "scriptstyle", "scriptscriptstyle":
		return &Node{Kind: NodeStyleSwitch, DisplaySwitch: false}
	case "nonumber", "notag", "relax", "allowbreak", "mathstrut", "strut":
		return nil
	}

	// Accents (\dot, \ddot, \vec, \hat, \bar, \tilde, \overline, \underline, ...).
	if acc, ok := lookupAccent(cmd); ok {
		base := p.parseRequiredArg(depth + 1)
		return &Node{Kind: NodeAccent, Accent: acc, Base: base}
	}

	// Horizontal braces. A following _ or ^ becomes the brace's centered label.
	if over, ok := lookupBrace(cmd); ok {
		base := p.parseRequiredArg(depth + 1)
		return &Node{Kind: NodeBrace, Base: base, BraceOver: over, Class: AtomOrd}
	}
	if p.eof() && isPartialBraceCommand(cmd) {
		return nil
	}

	// Font commands (\mathbb, \mathcal, \mathrm, \mathbf, \mathit, \text, ...).
	if fv, ok := lookupFontCommand(cmd); ok {
		if fv == FontText || fv == FontTextBold || fv == FontTextItalic {
			txt := p.parseRawBraceText()
			return &Node{Kind: NodeSymbol, Text: txt, Class: AtomOrd, Font: fv, ForceUpright: fv != FontTextItalic}
		}
		if fv == FontBlackboard || fv == FontCal || fv == FontFraktur {
			raw := p.parseRawBraceText()
			mapped := applyMathAlphabet(raw, fv)
			return &Node{Kind: NodeSymbol, Text: mapped, Class: AtomOrd, Font: fv, ForceUpright: true}
		}
		body := p.parseRequiredArg(depth + 1)
		return &Node{Kind: NodeFont, Font: fv, Base: body}
	}

	// Manual delimiter sizing (\big, \Bigl, \biggr, \Bigg, ...).
	if scale, cls, ok := lookupBigSize(cmd); ok {
		d := p.readDelimiterToken()
		return &Node{
			Kind:       NodeDelim,
			LeftDelim:  d,
			RightDelim: ".",
			DelimScale: scale,
			Class:      cls,
		}
	}

	// Known Greek letters, operators, arrows, relations, and STEM symbols.
	if sym, ok := lookupCommand(cmd); ok {
		return &Node{
			Kind:            NodeSymbol,
			Text:            sym.Glyph,
			Class:           sym.Class,
			BigOp:           sym.BigOp,
			Integral:        sym.Integral,
			LimitsInDisplay: sym.LimitsInDisplay,
			ForceUpright:    sym.Upright,
		}
	}

	// Graceful fallback for unknown commands: render stripped command name upright.
	return &Node{
		Kind:         NodeSymbol,
		Text:         cmd,
		Class:        AtomOrd,
		Font:         FontRoman,
		ForceUpright: true,
	}
}

// parseRawGroupSource captures the unparsed TeX inside {...} keeping nested braces balanced.
func (p *texParser) parseRawGroupSource() string {
	p.skipSpacesAndComments()
	if p.eof() || p.peek() != '{' {
		return ""
	}
	p.pos++
	start := p.pos
	depth := 1
	for !p.eof() && depth > 0 {
		r := p.src[p.pos]
		if r == '\\' {
			p.pos += 2
			if p.pos > len(p.src) {
				p.pos = len(p.src)
			}
			continue
		}
		if r == '{' {
			depth++
		} else if r == '}' {
			depth--
			if depth == 0 {
				res := string(p.src[start:p.pos])
				p.pos++
				return res
			}
		}
		p.pos++
	}
	return string(p.src[start:])
}

func (p *texParser) parseEnvironment(env string, depth int) *Node {
	if depth > maxParseDepth {
		return &Node{Kind: NodeRow}
	}
	// Optional column format spec on array / tabular / matrix* (e.g. \begin{array}{cc} or \begin{pmatrix*}[r]).
	if env == "array" || env == "tabular" || env == "subarray" {
		p.skipSpacesAndComments()
		if !p.eof() && p.peek() == '{' {
			_ = p.parseRawBraceText()
		}
	} else {
		p.skipSpacesAndComments()
		if !p.eof() && p.peek() == '[' {
			_ = p.parseOptionalBracketArg(depth + 1)
		}
	}

	body := p.readUntilEndEnv(env)
	rows := p.splitEnvGrid(body, depth+1)
	return &Node{
		Kind:  NodeMatrix,
		Text:  env,
		Rows:  rows,
		Class: AtomInner,
	}
}

// readUntilEndEnv scans raw runes until matching \end{env}, respecting nested \begin...\end.
// If EOF is reached mid-stream, it returns everything read so far.
func (p *texParser) readUntilEndEnv(targetEnv string) string {
	start := p.pos
	nested := 0
	for !p.eof() {
		if p.lookingAtCommand("begin") {
			saved := p.pos
			p.pos += len(`\begin`)
			_ = p.parseRawBraceText()
			nested++
			if p.pos == saved {
				p.pos++
			}
			continue
		}
		if p.lookingAtCommand("end") {
			endStart := p.pos
			p.pos += len(`\end`)
			name := strings.TrimSpace(p.parseRawBraceText())
			if nested > 0 {
				nested--
				continue
			}
			if name == targetEnv || name == "" || targetEnv == "" {
				return string(p.src[start:endStart])
			}
			// Mismatched \end during partial edit: still close cleanly.
			return string(p.src[start:endStart])
		}
		if p.src[p.pos] == '\\' && p.pos+1 < len(p.src) {
			p.pos += 2
			continue
		}
		p.pos++
	}
	return string(p.src[start:])
}

func (p *texParser) splitEnvGrid(body string, depth int) [][]*Node {
	runes := []rune(body)
	var rawRows []string
	braceDepth := 0
	envDepth := 0
	rowStart := 0

	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '%' {
			for i < len(runes) && runes[i] != '\n' {
				i++
			}
			continue
		}
		if r == '\\' {
			if i+1 < len(runes) && runes[i+1] == '\\' && braceDepth == 0 && envDepth == 0 {
				rawRows = append(rawRows, string(runes[rowStart:i]))
				i += 2
				// Skip optional row spacing like \\[4pt].
				for i < len(runes) && unicode.IsSpace(runes[i]) {
					i++
				}
				if i < len(runes) && runes[i] == '[' {
					for i < len(runes) && runes[i] != ']' {
						i++
					}
					if i < len(runes) && runes[i] == ']' {
						i++
					}
				}
				rowStart = i
				i-- // compensate for loop i++
				continue
			}
			// Track nested \begin / \end so inner matrices don't split outer rows!
			cmdName, nextIdx := peekCmdAt(runes, i)
			if cmdName == "begin" {
				envDepth++
				i = nextIdx - 1
				continue
			}
			if cmdName == "end" && envDepth > 0 {
				envDepth--
				i = nextIdx - 1
				continue
			}
			if i+1 < len(runes) {
				i++
			}
			continue
		}
		if r == '{' {
			braceDepth++
		} else if r == '}' && braceDepth > 0 {
			braceDepth--
		}
	}
	rawRows = append(rawRows, string(runes[rowStart:]))

	// Drop trailing completely empty row after final \\ before \end{...}.
	if len(rawRows) > 1 && strings.TrimSpace(rawRows[len(rawRows)-1]) == "" {
		rawRows = rawRows[:len(rawRows)-1]
	}

	rows := make([][]*Node, 0, len(rawRows))
	for _, rr := range rawRows {
		cells := splitRowCells(rr)
		parsedRow := make([]*Node, 0, len(cells))
		for _, cellSrc := range cells {
			cp := &texParser{src: []rune(strings.TrimSpace(cellSrc))}
			cellNode := cp.parseRow(depth+1, false, false)
			if cellNode == nil {
				cellNode = &Node{Kind: NodeRow}
			}
			parsedRow = append(parsedRow, cellNode)
		}
		rows = append(rows, parsedRow)
	}
	if len(rows) == 0 {
		rows = [][]*Node{{{Kind: NodeRow}}}
	}
	return rows
}

func peekCmdAt(runes []rune, idx int) (string, int) {
	if idx >= len(runes) || runes[idx] != '\\' {
		return "", idx + 1
	}
	j := idx + 1
	if j >= len(runes) || !isASCIIAlpha(runes[j]) {
		return "", min(j+1, len(runes))
	}
	for j < len(runes) && isASCIIAlpha(runes[j]) {
		j++
	}
	return string(runes[idx+1 : j]), j
}

func splitRowCells(row string) []string {
	runes := []rune(row)
	var cells []string
	braceDepth := 0
	envDepth := 0
	cellStart := 0

	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '\\' {
			cmdName, nextIdx := peekCmdAt(runes, i)
			if cmdName == "begin" {
				envDepth++
				i = nextIdx - 1
				continue
			}
			if cmdName == "end" && envDepth > 0 {
				envDepth--
				i = nextIdx - 1
				continue
			}
			if i+1 < len(runes) {
				i++
			}
			continue
		}
		if r == '{' {
			braceDepth++
		} else if r == '}' && braceDepth > 0 {
			braceDepth--
		} else if r == '&' && braceDepth == 0 && envDepth == 0 {
			cells = append(cells, string(runes[cellStart:i]))
			cellStart = i + 1
		}
	}
	cells = append(cells, string(runes[cellStart:]))
	return cells
}
