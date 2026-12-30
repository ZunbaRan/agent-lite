package uilab

import (
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Parse parses raw <Lab> markup with full streaming fault-tolerance:
//   - Input capped at 32 KiB (MaxInputBytes).
//   - Rule 1: Incomplete trailing <Tag attr="val at EOF is held back cleanly.
//   - Rule 2: Open containers (<Lab>, <Row>, <Tabs>, <Tab>, <Plot>, <Diagram>, <Scene3D>)
//     are auto-closed at EOF while streaming.
//   - Rule 3: <Script>...</Script> is held Pending until </Script> arrives.
//   - Rule 4: Unknown tags are skipped (keeping valid children) with a non-fatal
//     Diagnostic; mismatched closing tags close the nearest matching ancestor or are ignored.
func Parse(raw string, streaming bool) *LabSpec {
	spec := &LabSpec{
		Streaming: streaming,
	}

	src := raw
	if len(src) > MaxInputBytes {
		cut := MaxInputBytes
		for cut > 0 && !utf8.RuneStart(src[cut]) {
			cut--
		}
		if cut == 0 {
			cut = MaxInputBytes
		}
		src = src[:cut]
		spec.Diagnostics = append(spec.Diagnostics, Diagnostic{
			Severity: SeverityWarning,
			Message:  fmt.Sprintf("input exceeds %d bytes cap; truncated", MaxInputBytes),
			Offset:   cut,
		})
	}

	// Forgiving outer markdown code fence stripping if caller passed ```lab ... ```.
	src, heldFence := stripOptionalOuterFence(src, streaming)
	if heldFence {
		spec.HeldBackBytes = len(raw)
		spec.ImplicitRoot = true
		return spec
	}

	p := &labParser{
		src:       src,
		streaming: streaming,
		spec:      spec,
	}
	p.run()
	return spec
}

func stripOptionalOuterFence(src string, streaming bool) (string, bool) {
	trimmedLeft := strings.TrimLeft(src, " \t\r\n")
	if !strings.HasPrefix(trimmedLeft, "```") {
		return src, false
	}
	nl := strings.IndexByte(trimmedLeft, '\n')
	if nl < 0 {
		if streaming {
			return "", true
		}
		return src, false
	}
	body := trimmedLeft[nl+1:]
	trimmedRight := strings.TrimRight(body, " \t\r\n")
	if strings.HasSuffix(trimmedRight, "```") {
		body = trimmedRight[:len(trimmedRight)-3]
	} else if streaming {
		// Hold back trailing partial closing fence "`" or "``" at EOF.
		if strings.HasSuffix(body, "``") {
			body = body[:len(body)-2]
		} else if strings.HasSuffix(body, "`") {
			body = body[:len(body)-1]
		}
	}
	return body, false
}

type containerKind uint8

const (
	contRoot containerKind = iota
	contLab
	contRow
	contTabs
	contTab
	contPlot
	contDiagram
	contScene3D
	contUnknown
)

type stackFrame struct {
	kind    containerKind
	tagName string // lowercase tag name
	offset  int
	row     *RowSpec
	tabs    *TabsSpec
	tab     *TabSpec
	plot    *PlotSpec
	diagram *DiagramSpec
	scene3d *Scene3DSpec
}

type parsedAttr struct {
	name  string // lowercase attribute name
	raw   string // decoded string value
	bare  bool   // bare boolean flag like `dashed` or `reset`
}

type attrBag struct {
	list []parsedAttr
}

func (ab attrBag) get(names ...string) (string, bool) {
	for _, target := range names {
		for i := len(ab.list) - 1; i >= 0; i-- {
			if ab.list[i].name == target {
				return ab.list[i].raw, true
			}
		}
	}
	return "", false
}

func (ab attrBag) getValue() (string, bool) {
	// Forgiving defaultValue / initial / default -> value
	if v, ok := ab.get("value"); ok {
		return v, true
	}
	return ab.get("defaultvalue", "initial", "default")
}

func (ab attrBag) getBool(def bool, names ...string) (bool, bool) {
	for _, target := range names {
		for i := len(ab.list) - 1; i >= 0; i-- {
			if ab.list[i].name == target {
				if ab.list[i].bare {
					return true, true
				}
				return parseLooseBool(ab.list[i].raw, def), true
			}
		}
	}
	return def, false
}

func (ab attrBag) getFloat(def float64, names ...string) (float64, bool) {
	raw, ok := ab.get(names...)
	if !ok {
		return def, false
	}
	s := strings.TrimSpace(raw)
	s = strings.TrimSuffix(s, "px")
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return def, false
	}
	return f, true
}

func (ab attrBag) getInt(def int, names ...string) (int, bool) {
	f, ok := ab.getFloat(float64(def), names...)
	if !ok {
		return def, false
	}
	return int(math.Round(f)), true
}

type labParser struct {
	src            string
	pos            int
	streaming      bool
	spec           *LabSpec
	stack          []stackFrame
	sawExplicitLab bool
	lastAutoVoid   string // tracks just-auto-closed void tag to absorb optional </Slider> silently
	ctrlSeq        int
	tabsSeq        int
	presetSeq      int
	sceneSeq       int
}

func (p *labParser) addDiag(sev Severity, tag, attr, msg string, offset int) {
	p.spec.Diagnostics = append(p.spec.Diagnostics, Diagnostic{
		Severity: sev,
		Tag:      tag,
		Attr:     attr,
		Message:  msg,
		Offset:   offset,
	})
}

func (p *labParser) run() {
	p.stack = []stackFrame{{kind: contRoot, tagName: ""}}
	n := len(p.src)

	for p.pos < n {
		lt := strings.IndexByte(p.src[p.pos:], '<')
		if lt < 0 {
			p.handleInterTagText(p.src[p.pos:], p.pos, true)
			p.pos = n
			break
		}
		if lt > 0 {
			p.handleInterTagText(p.src[p.pos:p.pos+lt], p.pos, false)
			p.pos += lt
		}

		tagStart := p.pos
		// Comment <!-- ... -->
		if strings.HasPrefix(p.src[tagStart:], "<!--") {
			endComment := strings.Index(p.src[tagStart+4:], "-->")
			if endComment < 0 {
				p.spec.HeldBackBytes += n - tagStart
				p.pos = n
				break
			}
			p.pos = tagStart + 4 + endComment + 3
			continue
		}
		// Partial "<!" or "<!-" at EOF, or other SGML/XML declarations <!DOCTYPE ...> / <?xml ...?>
		if tagStart+1 == n ||
			(strings.HasPrefix(p.src[tagStart:], "<!") && len(p.src)-tagStart < 4 && strings.HasPrefix("<!--", p.src[tagStart:])) {
			if p.streaming || tagStart+1 == n {
				p.spec.HeldBackBytes += n - tagStart
				p.pos = n
				break
			}
		}
		if tagStart+1 < n && (p.src[tagStart+1] == '!' || p.src[tagStart+1] == '?') {
			gtRel := strings.IndexByte(p.src[tagStart+2:], '>')
			if gtRel < 0 {
				p.spec.HeldBackBytes += n - tagStart
				p.pos = n
				break
			}
			p.pos = tagStart + 2 + gtRel + 1
			continue
		}

		// Closing tag </Tag>
		if tagStart+1 < n && p.src[tagStart+1] == '/' {
			if tagStart+2 == n {
				p.spec.HeldBackBytes += n - tagStart
				p.pos = n
				break
			}
			if !isTagNameStartByte(p.src[tagStart+2]) && p.src[tagStart+2] != '>' {
				p.handleInterTagText("<", tagStart, false)
				p.pos++
				continue
			}
			gtRel := strings.IndexByte(p.src[tagStart+2:], '>')
			if gtRel < 0 {
				p.spec.HeldBackBytes += n - tagStart
				p.pos = n
				break
			}
			closeRaw := strings.TrimSpace(p.src[tagStart+2 : tagStart+2+gtRel])
			closeName := strings.ToLower(closeRaw)
			p.pos = tagStart + 2 + gtRel + 1
			p.handleCloseTag(closeName, tagStart)
			continue
		}

		// Opening tag <Tag ...>
		if !isTagNameStartByte(p.src[tagStart+1]) {
			// Literal '<' (e.g. math expression or text "a < b")
			p.handleInterTagText("<", tagStart, false)
			p.pos++
			continue
		}

		tagName, attrs, selfClosing, nextPos, incomplete := p.scanOpenTag(tagStart)
		if incomplete {
			// Rule 1: Incomplete trailing <Tag attr="val at EOF is held back cleanly!
			p.spec.HeldBackBytes += n - tagStart
			p.pos = n
			if !p.streaming {
				p.addDiag(SeverityWarning, tagName, "", "incomplete trailing tag held back at EOF", tagStart)
			}
			break
		}
		p.pos = nextPos
		p.handleOpenTag(tagName, attrs, selfClosing, tagStart)
	}

	// Unwind & finalize any open containers at EOF (Rule 2).
	for len(p.stack) > 1 {
		top := p.stack[len(p.stack)-1]
		if !p.streaming && top.kind != contUnknown {
			p.addDiag(SeverityWarning, top.tagName, "", fmt.Sprintf("unclosed <%s> auto-closed at EOF", top.tagName), top.offset)
		}
		p.popFrame()
	}

	if !p.sawExplicitLab {
		p.spec.ImplicitRoot = true
	}
}

func isTagNameStartByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isTagNameContByte(c byte) bool {
	return isTagNameStartByte(c) || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == ':'
}

func (p *labParser) scanOpenTag(start int) (tagName string, attrs attrBag, selfClosing bool, nextPos int, incomplete bool) {
	s := p.src
	n := len(s)
	i := start + 1
	for i < n && isTagNameContByte(s[i]) {
		i++
	}
	if i >= n {
		return strings.ToLower(s[start+1:]), attrBag{}, false, n, true
	}
	tagName = strings.ToLower(s[start+1 : i])

	var list []parsedAttr
	for {
		for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r' || s[i] == ',') {
			i++
		}
		if i >= n {
			return tagName, attrBag{list: list}, false, n, true
		}
		if s[i] == '>' {
			return tagName, attrBag{list: list}, false, i + 1, false
		}
		if s[i] == '/' {
			if i+1 >= n {
				return tagName, attrBag{list: list}, true, n, true
			}
			if s[i+1] == '>' {
				return tagName, attrBag{list: list}, true, i + 2, false
			}
			i++
			continue
		}

		// Scan attribute name
		attrStart := i
		for i < n && s[i] != '=' && s[i] != '>' && s[i] != ' ' && s[i] != '\t' && s[i] != '\n' && s[i] != '\r' &&
			!(s[i] == '/' && (i+1 >= n || s[i+1] == '>')) {
			i++
		}
		if i >= n {
			return tagName, attrBag{list: list}, false, n, true
		}
		attrName := strings.ToLower(strings.TrimSpace(s[attrStart:i]))
		if attrName == "" {
			i++
			continue
		}

		for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
			i++
		}
		if i >= n {
			return tagName, attrBag{list: list}, false, n, true
		}
		if s[i] != '=' {
			// Bare boolean attribute (e.g. dashed, muted, reset, wireframe)
			list = append(list, parsedAttr{name: attrName, raw: "true", bare: true})
			continue
		}
		i++ // consume '='
		for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
			i++
		}
		if i >= n {
			return tagName, attrBag{list: list}, false, n, true
		}

		// Scan attribute value: "...", '...', {...}, or unquoted
		c := s[i]
		if c == '"' || c == '\'' {
			quote := c
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				ch := s[i]
				if ch == '\\' && i+1 < n && s[i+1] == quote {
					sb.WriteByte(quote)
					i += 2
					continue
				}
				if ch == quote {
					i++
					closed = true
					break
				}
				sb.WriteByte(ch)
				i++
			}
			if !closed {
				return tagName, attrBag{list: list}, false, n, true
			}
			list = append(list, parsedAttr{name: attrName, raw: html.UnescapeString(sb.String())})
			continue
		}

		if c == '{' {
			i++
			valStart := i
			depth := 1
			var inQuote byte
			for i < n && depth > 0 {
				ch := s[i]
				if inQuote != 0 {
					if ch == '\\' && i+1 < n {
						i += 2
						continue
					}
					if ch == inQuote {
						inQuote = 0
					}
					i++
					continue
				}
				if ch == '"' || ch == '\'' {
					inQuote = ch
					i++
					continue
				}
				if ch == '{' {
					depth++
				} else if ch == '}' {
					depth--
					if depth == 0 {
						break
					}
				}
				i++
			}
			if depth > 0 {
				return tagName, attrBag{list: list}, false, n, true
			}
			inner := strings.TrimSpace(s[valStart:i])
			i++ // consume closing '}'
			inner = trimMatchingQuotes(inner)
			list = append(list, parsedAttr{name: attrName, raw: html.UnescapeString(inner)})
			continue
		}

		// Unquoted value: stops at whitespace, '>', or '/>' (allowing '/' inside e.g. v=0,pi/2)
		valStart := i
		for i < n {
			ch := s[i]
			if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '>' {
				break
			}
			if ch == '/' && (i+1 >= n || s[i+1] == '>') {
				break
			}
			i++
		}
		if i >= n {
			// Still at EOF before seeing closing '>' of tag -> hold back!
			return tagName, attrBag{list: list}, false, n, true
		}
		valRaw := html.UnescapeString(strings.TrimSpace(s[valStart:i]))
		list = append(list, parsedAttr{name: attrName, raw: valRaw})
	}
}

func (p *labParser) handleInterTagText(chunk string, offset int, atEOF bool) {
	if strings.TrimSpace(chunk) == "" {
		return
	}
	if atEOF && p.streaming {
		chunk = trimIncompleteUTF8Tail(chunk)
	}
	// Bare prose inside a layout container becomes an implicit <Text> node.
	cleaned := html.UnescapeString(strings.TrimSpace(chunk))
	if cleaned == "" {
		return
	}
	segs, pending := parseTextSegments(cleaned, atEOF && p.streaming)
	ts := TextSpec{
		Raw:      cleaned,
		Segments: segs,
		Pending:  pending,
		Offset:   offset,
	}
	p.spec.Texts = append(p.spec.Texts, ts)
	tsCopy := ts
	p.attachLayoutNode(Node{Kind: NodeText, Text: &tsCopy})
}

func (p *labParser) nearestContainerFrame() *stackFrame {
	for i := len(p.stack) - 1; i >= 0; i-- {
		if p.stack[i].kind != contUnknown {
			return &p.stack[i]
		}
	}
	return &p.stack[0]
}

func (p *labParser) attachLayoutNode(node Node) {
	for i := len(p.stack) - 1; i >= 0; i-- {
		f := &p.stack[i]
		switch f.kind {
		case contRow:
			f.row.Children = append(f.row.Children, node)
			return
		case contTab:
			f.tab.Children = append(f.tab.Children, node)
			return
		case contTabs:
			// Direct non-<Tab> child inside <Tabs>: create an implicit default Tab so nothing is lost.
			if len(f.tabs.Tabs) == 0 {
				f.tabs.Tabs = append(f.tabs.Tabs, TabSpec{ID: "tab-1", Title: "Tab 1"})
			}
			last := &f.tabs.Tabs[len(f.tabs.Tabs)-1]
			last.Children = append(last.Children, node)
			return
		case contLab, contRoot:
			p.spec.Children = append(p.spec.Children, node)
			return
		}
	}
	p.spec.Children = append(p.spec.Children, node)
}

func (p *labParser) popFrame() {
	if len(p.stack) <= 1 {
		return
	}
	top := p.stack[len(p.stack)-1]
	p.stack = p.stack[:len(p.stack)-1]

	switch top.kind {
	case contRow:
		rowCopy := *top.row
		p.attachLayoutNode(Node{Kind: NodeRow, Row: &rowCopy})
	case contTab:
		// Attach completed TabSpec to enclosing <Tabs>
		for i := len(p.stack) - 1; i >= 0; i-- {
			if p.stack[i].kind == contTabs {
				p.stack[i].tabs.Tabs = append(p.stack[i].tabs.Tabs, *top.tab)
				return
			}
		}
		// Fallback if <Tab> appeared without <Tabs>: wrap in implicit <Tabs>.
		p.tabsSeq++
		implicit := TabsSpec{
			Name:  fmt.Sprintf("__tabs_%d", p.tabsSeq),
			Value: top.tab.ID,
			Tabs:  []TabSpec{*top.tab},
		}
		p.attachLayoutNode(Node{Kind: NodeTabs, Tabs: &implicit})
	case contTabs:
		if len(top.tabs.Tabs) > 0 {
			matched := false
			for _, tb := range top.tabs.Tabs {
				if tb.ID == top.tabs.Value {
					matched = true
					break
				}
			}
			if !matched {
				top.tabs.Value = top.tabs.Tabs[0].ID
			}
		}
		tabsCopy := *top.tabs
		p.attachLayoutNode(Node{Kind: NodeTabs, Tabs: &tabsCopy})
	case contPlot:
		plotCopy := *top.plot
		p.spec.Plots = append(p.spec.Plots, plotCopy)
		p.attachLayoutNode(Node{Kind: NodePlot, Plot: &plotCopy})
	case contDiagram:
		diagCopy := *top.diagram
		p.spec.Diagrams = append(p.spec.Diagrams, diagCopy)
		p.attachLayoutNode(Node{Kind: NodeDiagram, Diagram: &diagCopy})
	case contScene3D:
		sceneCopy := *top.scene3d
		p.spec.Scenes3D = append(p.spec.Scenes3D, sceneCopy)
		p.attachLayoutNode(Node{Kind: NodeScene3D, Scene3D: &sceneCopy})
	}
}

func (p *labParser) handleCloseTag(closeName string, offset int) {
	if closeName == "" {
		return
	}
	// Silently absorb optional redundant closing tags for void elements (e.g. <Slider ...></Slider>).
	if p.lastAutoVoid != "" && closeName == p.lastAutoVoid {
		p.lastAutoVoid = ""
		return
	}
	p.lastAutoVoid = ""

	// Rule 4: Mismatched closing tags close nearest matching ancestor or are ignored.
	matchIdx := -1
	for i := len(p.stack) - 1; i >= 1; i-- {
		if p.stack[i].tagName == closeName {
			matchIdx = i
			break
		}
	}
	if matchIdx < 0 {
		p.addDiag(SeverityWarning, closeName, "", fmt.Sprintf("unmatched closing tag </%s> ignored", closeName), offset)
		return
	}
	for len(p.stack)-1 > matchIdx {
		skipped := p.stack[len(p.stack)-1]
		if skipped.kind != contUnknown {
			p.addDiag(SeverityWarning, skipped.tagName, "", fmt.Sprintf("implicitly closed <%s> before </%s>", skipped.tagName, closeName), offset)
		}
		p.popFrame()
	}
	p.popFrame()
}

func (p *labParser) handleOpenTag(tagName string, attrs attrBag, selfClosing bool, offset int) {
	p.lastAutoVoid = ""

	switch tagName {
	case "lab":
		p.sawExplicitLab = true
		if id, ok := attrs.get("id", "name"); ok && p.spec.ID == "" {
			p.spec.ID = strings.TrimSpace(id)
		}
		if title, ok := attrs.get("title", "label"); ok && p.spec.Title == "" {
			p.spec.Title = strings.TrimSpace(title)
		}
		if !selfClosing {
			p.stack = append(p.stack, stackFrame{kind: contLab, tagName: "lab", offset: offset})
		}

	case "row":
		gap, _ := attrs.getFloat(12, "gap", "spacing")
		if gap < 0 {
			gap = 0
		}
		row := &RowSpec{Gap: gap}
		if selfClosing {
			p.attachLayoutNode(Node{Kind: NodeRow, Row: row})
		} else {
			p.stack = append(p.stack, stackFrame{kind: contRow, tagName: "row", offset: offset, row: row})
		}

	case "tabs":
		p.tabsSeq++
		name, _ := attrs.get("name", "id")
		name = strings.TrimSpace(name)
		if name == "" {
			name = fmt.Sprintf("__tabs_%d", p.tabsSeq)
		}
		val, _ := attrs.getValue()
		tabs := &TabsSpec{
			Name:  name,
			Value: strings.TrimSpace(val),
		}
		if selfClosing {
			p.attachLayoutNode(Node{Kind: NodeTabs, Tabs: tabs})
		} else {
			p.stack = append(p.stack, stackFrame{kind: contTabs, tagName: "tabs", offset: offset, tabs: tabs})
		}

	case "tab":
		// Auto-close sibling <Tab> if author omitted </Tab> before next <Tab>.
		if top := p.nearestContainerFrame(); top.kind == contTab {
			p.handleCloseTag("tab", offset)
		}
		id, _ := attrs.get("id", "value", "name")
		title, _ := attrs.get("title", "label")
		id = strings.TrimSpace(id)
		title = strings.TrimSpace(title)
		tabIdx := 1
		if top := p.nearestContainerFrame(); top.kind == contTabs {
			tabIdx = len(top.tabs.Tabs) + 1
		}
		if id == "" && title != "" {
			id = title
		} else if id == "" {
			id = fmt.Sprintf("tab-%d", tabIdx)
		}
		if title == "" {
			title = id
		}
		tab := &TabSpec{ID: id, Title: title}
		if selfClosing {
			p.stack = append(p.stack, stackFrame{kind: contTab, tagName: "tab", offset: offset, tab: tab})
			p.popFrame()
		} else {
			p.stack = append(p.stack, stackFrame{kind: contTab, tagName: "tab", offset: offset, tab: tab})
		}

	case "slider":
		ctrl := p.parseSlider(attrs, offset)
		p.registerControl(ctrl, selfClosing, tagName)

	case "number":
		ctrl := p.parseNumber(attrs, offset)
		p.registerControl(ctrl, selfClosing, tagName)

	case "choice":
		ctrl := p.parseChoice(attrs, offset)
		p.registerControl(ctrl, selfClosing, tagName)

	case "toggle":
		ctrl := p.parseToggle(attrs, offset)
		p.registerControl(ctrl, selfClosing, tagName)

	case "preset":
		preset := p.parsePreset(attrs)
		p.spec.Presets = append(p.spec.Presets, preset)
		prCopy := preset
		p.attachLayoutNode(Node{Kind: NodePreset, Preset: &prCopy})
		if !selfClosing {
			p.lastAutoVoid = tagName
		}

	case "let":
		name, _ := attrs.get("name", "id")
		name = strings.TrimSpace(name)
		expr, _ := attrs.get("value", "expr")
		if name == "" {
			p.addDiag(SeverityWarning, "let", "name", "<Let> missing name attribute", offset)
		} else {
			ls := LetSpec{Name: name, Expr: strings.TrimSpace(expr), Offset: offset}
			p.spec.Lets = append(p.spec.Lets, ls)
			lsCopy := ls
			p.attachLayoutNode(Node{Kind: NodeLet, Let: &lsCopy})
		}
		if !selfClosing {
			p.lastAutoVoid = tagName
		}

	case "script":
		p.parseScriptElement(selfClosing, offset)

	case "value":
		vs := p.parseValueSpec(attrs, offset)
		p.spec.Values = append(p.spec.Values, vs)
		vsCopy := vs
		p.attachLayoutNode(Node{Kind: NodeValue, Value: &vsCopy})
		if !selfClosing {
			p.lastAutoVoid = tagName
		}

	case "text":
		p.parseTextElement(attrs, selfClosing, offset)

	case "callout":
		p.parseCalloutElement(attrs, selfClosing, offset)

	case "plot":
		plot := p.parsePlotSpec(attrs, offset)
		if selfClosing {
			p.spec.Plots = append(p.spec.Plots, *plot)
			p.attachLayoutNode(Node{Kind: NodePlot, Plot: plot})
		} else {
			p.stack = append(p.stack, stackFrame{kind: contPlot, tagName: "plot", offset: offset, plot: plot})
		}

	case "curve":
		p.parseCurveSpec(attrs, selfClosing, offset)

	case "point":
		p.parsePlotPointSpec(attrs, selfClosing, offset)

	case "bars":
		p.parseBarsSpec(attrs, selfClosing, offset)

	case "diagram":
		diag := p.parseDiagramSpec(attrs, offset)
		if selfClosing {
			p.spec.Diagrams = append(p.spec.Diagrams, *diag)
			p.attachLayoutNode(Node{Kind: NodeDiagram, Diagram: diag})
		} else {
			p.stack = append(p.stack, stackFrame{kind: contDiagram, tagName: "diagram", offset: offset, diagram: diag})
		}

	case "rect", "line", "arrow", "circle", "arc", "polygon", "label":
		p.parseDiagramPrimitive(tagName, attrs, selfClosing, offset)

	case "scene3d":
		scene := p.parseScene3DSpec(attrs, offset)
		if selfClosing {
			p.spec.Scenes3D = append(p.spec.Scenes3D, *scene)
			p.attachLayoutNode(Node{Kind: NodeScene3D, Scene3D: scene})
		} else {
			p.stack = append(p.stack, stackFrame{kind: contScene3D, tagName: "scene3d", offset: offset, scene3d: scene})
		}

	case "mesh3d":
		p.parseMesh3DSpec(attrs, selfClosing, offset)

	case "curve3d":
		p.parseCurve3DSpec(attrs, selfClosing, offset)

	case "point3d":
		p.parsePoint3DSpec(attrs, selfClosing, offset)

	case "arrow3d":
		p.parseArrow3DSpec(attrs, selfClosing, offset)

	default:
		// Rule 4: Unknown tags are skipped (keeping valid children) with a non-fatal Diagnostic.
		p.addDiag(SeverityWarning, tagName, "", fmt.Sprintf("unknown tag <%s> skipped", tagName), offset)
		if !selfClosing {
			p.stack = append(p.stack, stackFrame{kind: contUnknown, tagName: tagName, offset: offset})
		}
	}
}

func (p *labParser) registerControl(ctrl ControlSpec, selfClosing bool, tagName string) {
	p.spec.Controls = append(p.spec.Controls, ctrl)
	cCopy := ctrl
	p.attachLayoutNode(Node{Kind: NodeControl, Control: &cCopy})
	if !selfClosing {
		p.lastAutoVoid = tagName
	}
}

func (p *labParser) resolveControlName(attrs attrBag, prefix string, offset int) string {
	name, _ := attrs.get("name", "id")
	name = strings.TrimSpace(name)
	if name == "" {
		p.ctrlSeq++
		name = fmt.Sprintf("%s_%d", prefix, p.ctrlSeq)
		p.addDiag(SeverityWarning, prefix, "name", fmt.Sprintf("<%s> missing name; assigned %q", prefix, name), offset)
	}
	return name
}

func (p *labParser) parseSlider(attrs attrBag, offset int) ControlSpec {
	name := p.resolveControlName(attrs, "slider", offset)
	label, _ := attrs.get("label", "title")
	label = strings.TrimSpace(label)
	if label == "" {
		label = name
	}
	minVal, _ := attrs.getFloat(0, "min")
	maxVal, _ := attrs.getFloat(100, "max")
	if minVal > maxVal {
		minVal, maxVal = maxVal, minVal
	}
	step, _ := attrs.getFloat(0, "step")
	if step < 0 {
		step = -step
	}
	val := minVal
	if rawVal, ok := attrs.getValue(); ok {
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(rawVal), 64); err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			val = parsed
		}
	}
	if val < minVal {
		val = minVal
	}
	if val > maxVal {
		val = maxVal
	}
	unit, _ := attrs.get("unit")
	return ControlSpec{
		Kind:   ControlSlider,
		Name:   name,
		Label:  label,
		Min:    minVal,
		Max:    maxVal,
		HasMin: true,
		HasMax: true,
		Step:   step,
		NumVal: val,
		Unit:   strings.TrimSpace(unit),
	}
}

func (p *labParser) parseNumber(attrs attrBag, offset int) ControlSpec {
	name := p.resolveControlName(attrs, "number", offset)
	label, _ := attrs.get("label", "title")
	label = strings.TrimSpace(label)
	if label == "" {
		label = name
	}
	minVal, hasMin := attrs.getFloat(0, "min")
	maxVal, hasMax := attrs.getFloat(0, "max")
	if hasMin && hasMax && minVal > maxVal {
		minVal, maxVal = maxVal, minVal
	}
	step, _ := attrs.getFloat(0, "step")
	if step < 0 {
		step = -step
	}
	val := 0.0
	if hasMin {
		val = minVal
	}
	if rawVal, ok := attrs.getValue(); ok {
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(rawVal), 64); err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			val = parsed
		}
	}
	if hasMin && val < minVal {
		val = minVal
	}
	if hasMax && val > maxVal {
		val = maxVal
	}
	unit, _ := attrs.get("unit")
	return ControlSpec{
		Kind:   ControlNumber,
		Name:   name,
		Label:  label,
		Min:    minVal,
		Max:    maxVal,
		HasMin: hasMin,
		HasMax: hasMax,
		Step:   step,
		NumVal: val,
		Unit:   strings.TrimSpace(unit),
	}
}

func (p *labParser) parseChoice(attrs attrBag, offset int) ControlSpec {
	name := p.resolveControlName(attrs, "choice", offset)
	label, _ := attrs.get("label", "title")
	label = strings.TrimSpace(label)
	if label == "" {
		label = name
	}
	rawOpts, _ := attrs.get("options", "items", "choices")
	rawOpts = strings.TrimSpace(rawOpts)
	if strings.HasPrefix(rawOpts, "[") && strings.HasSuffix(rawOpts, "]") {
		rawOpts = rawOpts[1 : len(rawOpts)-1]
	}
	var opts []string
	for _, part := range splitTopLevel(rawOpts, ",;|") {
		cleaned := strings.TrimSpace(trimMatchingQuotes(strings.TrimSpace(part)))
		if cleaned != "" {
			opts = append(opts, cleaned)
		}
	}
	val, _ := attrs.getValue()
	val = strings.TrimSpace(trimMatchingQuotes(strings.TrimSpace(val)))
	if len(opts) > 0 {
		matched := ""
		for _, opt := range opts {
			if opt == val {
				matched = opt
				break
			}
		}
		if matched == "" {
			for _, opt := range opts {
				if strings.EqualFold(opt, val) {
					matched = opt
					break
				}
			}
		}
		if matched == "" {
			matched = opts[0]
		}
		val = matched
	}
	return ControlSpec{
		Kind:    ControlChoice,
		Name:    name,
		Label:   label,
		Options: opts,
		StrVal:  val,
	}
}

func (p *labParser) parseToggle(attrs attrBag, offset int) ControlSpec {
	name := p.resolveControlName(attrs, "toggle", offset)
	label, _ := attrs.get("label", "title")
	label = strings.TrimSpace(label)
	if label == "" {
		label = name
	}
	val := false
	if b, ok := attrs.getBool(false, "value", "defaultvalue", "initial", "default", "checked"); ok {
		val = b
	}
	return ControlSpec{
		Kind:    ControlToggle,
		Name:    name,
		Label:   label,
		BoolVal: val,
	}
}

func (p *labParser) parsePreset(attrs attrBag) PresetSpec {
	p.presetSeq++
	id, _ := attrs.get("id", "name")
	id = strings.TrimSpace(id)
	if id == "" {
		id = fmt.Sprintf("preset_%d", p.presetSeq)
	}
	reset, _ := attrs.getBool(false, "reset")
	label, _ := attrs.get("label", "title")
	label = strings.TrimSpace(label)
	if label == "" {
		if reset {
			label = "重置"
		} else {
			label = fmt.Sprintf("预设 %d", p.presetSeq)
		}
	}
	var assignments []PresetAssignment
	if rawSet, ok := attrs.get("set", "values"); ok {
		for _, pair := range splitTopLevel(rawSet, ",;") {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			eq := strings.IndexByte(pair, '=')
			if eq <= 0 {
				continue
			}
			k := strings.TrimSpace(pair[:eq])
			v := strings.TrimSpace(pair[eq+1:])
			if k != "" {
				assignments = append(assignments, PresetAssignment{Name: k, RawValue: v})
			}
		}
	}
	return PresetSpec{
		ID:    id,
		Label: label,
		Set:   assignments,
		Reset: reset,
	}
}

// parseScriptElement implements Rule 3: wait until </Script> arrives before
// executing the script (hold <Script> pending while unclosed!).
func (p *labParser) parseScriptElement(selfClosing bool, offset int) {
	if selfClosing {
		ss := ScriptSpec{Code: "", Pending: false, Offset: offset}
		p.spec.Scripts = append(p.spec.Scripts, ss)
		return
	}
	closeStart, closeEnd, found := findCaseInsensitiveCloseTag(p.src, p.pos, "script")
	if !found {
		ss := ScriptSpec{Code: "", Pending: true, Offset: offset}
		p.spec.Scripts = append(p.spec.Scripts, ss)
		if !p.streaming {
			p.addDiag(SeverityWarning, "script", "", "unclosed <Script> tag held pending", offset)
		}
		p.spec.HeldBackBytes += len(p.src) - p.pos
		p.pos = len(p.src)
		return
	}
	code := html.UnescapeString(p.src[p.pos:closeStart])
	p.pos = closeEnd
	ss := ScriptSpec{Code: code, Pending: false, Offset: offset}
	p.spec.Scripts = append(p.spec.Scripts, ss)
	ssCopy := ss
	p.attachLayoutNode(Node{Kind: NodeScript, Script: &ssCopy})
}

func (p *labParser) parseValueSpec(attrs attrBag, offset int) ValueSpec {
	label, _ := attrs.get("label", "title", "name")
	expr, _ := attrs.get("value", "expr")
	unit, _ := attrs.get("unit")
	digits, hasDigits := attrs.getInt(2, "digits", "precision", "decimals")
	if digits < 0 {
		digits = 0
	} else if digits > 12 {
		digits = 12
	}
	toneRaw, _ := attrs.get("tone", "color")
	return ValueSpec{
		Label:     strings.TrimSpace(label),
		Expr:      strings.TrimSpace(expr),
		Unit:      strings.TrimSpace(unit),
		Digits:    digits,
		HasDigits: hasDigits,
		Tone:      NormalizeTone(toneRaw, "neutral"),
		Offset:    offset,
	}
}

func (p *labParser) parseTextElement(attrs attrBag, selfClosing bool, offset int) {
	ts := p.parseTextBody("text", attrs, selfClosing, offset)
	p.spec.Texts = append(p.spec.Texts, ts)
	p.attachLayoutNode(Node{Kind: NodeText, Text: &ts})
}

func (p *labParser) parseCalloutElement(attrs attrBag, selfClosing bool, offset int) {
	when, _ := attrs.get("when", "if")
	anchor, _ := attrs.get("anchor", "section")
	tone, _ := attrs.get("tone", "kind", "color")
	ts := p.parseTextBody("callout", attrs, selfClosing, offset)
	cs := CalloutSpec{
		When:   strings.TrimSpace(when),
		Anchor: strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(anchor), "#")),
		Tone:   normalizeCalloutTone(tone),
		Text:   ts,
		Offset: offset,
	}
	p.spec.Callouts = append(p.spec.Callouts, cs)
	p.attachLayoutNode(Node{Kind: NodeCallout, Callout: &cs})
}

// parseTextBody reads the prose inside <Text> or <Callout> up to its closing
// tag, or the text attribute of the self-closing form.
func (p *labParser) parseTextBody(tag string, attrs attrBag, selfClosing bool, offset int) TextSpec {
	if selfClosing {
		raw, _ := attrs.get("text", "value", "label")
		segs, _ := parseTextSegments(raw, false)
		return TextSpec{Raw: raw, Segments: segs, Offset: offset}
	}
	closeStart, closeEnd, found := findCaseInsensitiveCloseTag(p.src, p.pos, tag)
	var rawInner string
	atEOF := false
	if found {
		rawInner = p.src[p.pos:closeStart]
		p.pos = closeEnd
	} else {
		rawInner = p.src[p.pos:]
		p.pos = len(p.src)
		atEOF = true
		if p.streaming {
			var held int
			rawInner, held = holdBackTrailingTagFragment(rawInner)
			p.spec.HeldBackBytes += held
			rawInner = trimIncompleteUTF8Tail(rawInner)
		} else {
			p.addDiag(SeverityWarning, tag, "", fmt.Sprintf("unclosed <%s> auto-closed at EOF", tag), offset)
		}
	}
	decoded := html.UnescapeString(rawInner)
	segs, pending := parseTextSegments(decoded, atEOF && p.streaming)
	return TextSpec{
		Raw:      decoded,
		Segments: segs,
		Pending:  pending,
		Offset:   offset,
	}
}

func (p *labParser) parsePlotSpec(attrs attrBag, offset int) *PlotSpec {
	title, _ := attrs.get("title", "label")
	xVar, _ := attrs.get("x", "var")
	xVar = strings.TrimSpace(xVar)
	if xVar == "" {
		xVar = "x"
	}
	fromExpr, ok := attrs.get("from", "xmin")
	if !ok || strings.TrimSpace(fromExpr) == "" {
		fromExpr = "0"
	}
	toExpr, ok := attrs.get("to", "xmax")
	if !ok || strings.TrimSpace(toExpr) == "" {
		toExpr = "10"
	}
	samples, _ := attrs.getInt(320, "samples", "steps")
	if samples < 2 {
		samples = 2
	} else if samples > 4096 {
		samples = 4096
	}
	xlabel, _ := attrs.get("xlabel")
	ylabel, _ := attrs.get("ylabel")
	yminExpr, _ := attrs.get("ymin")
	ymaxExpr, _ := attrs.get("ymax")
	scaleRaw, _ := attrs.get("scale")
	scale := "linear"
	if strings.EqualFold(strings.TrimSpace(scaleRaw), "log") {
		scale = "log"
	}
	height, _ := attrs.getFloat(220, "height")
	if height <= 0 {
		height = 220
	}
	return &PlotSpec{
		Title:    strings.TrimSpace(title),
		XVar:     xVar,
		FromExpr: strings.TrimSpace(fromExpr),
		ToExpr:   strings.TrimSpace(toExpr),
		Samples:  samples,
		XLabel:   strings.TrimSpace(xlabel),
		YLabel:   strings.TrimSpace(ylabel),
		YMinExpr: strings.TrimSpace(yminExpr),
		YMaxExpr: strings.TrimSpace(ymaxExpr),
		Scale:    scale,
		Height:   height,
		Offset:   offset,
	}
}

func (p *labParser) currentPlot(tag string, offset int) *PlotSpec {
	for i := len(p.stack) - 1; i >= 0; i-- {
		if p.stack[i].kind == contPlot {
			return p.stack[i].plot
		}
	}
	p.addDiag(SeverityWarning, tag, "", fmt.Sprintf("<%s> outside <Plot> ignored", tag), offset)
	return nil
}

func (p *labParser) parseCurveSpec(attrs attrBag, selfClosing bool, offset int) {
	if !selfClosing {
		p.lastAutoVoid = "curve"
	}
	plot := p.currentPlot("curve", offset)
	if plot == nil {
		return
	}
	yExpr, _ := attrs.get("y", "expr", "value", "series", "data")
	xExpr, _ := attrs.get("x")
	label, _ := attrs.get("label", "name", "title")
	dashed, _ := attrs.getBool(false, "dashed")
	muted, _ := attrs.getBool(false, "muted")
	toneRaw, _ := attrs.get("tone", "color")
	fallbackTone := "primary"
	if muted && strings.TrimSpace(toneRaw) == "" {
		fallbackTone = "muted"
	}
	plot.Curves = append(plot.Curves, CurveSpec{
		XExpr:  strings.TrimSpace(xExpr),
		YExpr:  strings.TrimSpace(yExpr),
		Label:  strings.TrimSpace(label),
		Dashed: dashed,
		Tone:   NormalizeTone(toneRaw, fallbackTone),
		Offset: offset,
	})
}

func (p *labParser) parsePlotPointSpec(attrs attrBag, selfClosing bool, offset int) {
	if !selfClosing {
		p.lastAutoVoid = "point"
	}
	plot := p.currentPlot("point", offset)
	if plot == nil {
		return
	}
	xExpr, _ := attrs.get("x")
	yExpr, _ := attrs.get("y")
	label, _ := attrs.get("label", "text", "title")
	label = strings.TrimSpace(label)
	segs, _ := parseTextSegments(label, false)
	toneRaw, _ := attrs.get("tone", "color")
	plot.Points = append(plot.Points, PlotPointSpec{
		XExpr:    strings.TrimSpace(xExpr),
		YExpr:    strings.TrimSpace(yExpr),
		Label:    label,
		Segments: segs,
		Tone:     NormalizeTone(toneRaw, "primary"),
		Offset:   offset,
	})
}

func (p *labParser) parseBarsSpec(attrs attrBag, selfClosing bool, offset int) {
	if !selfClosing {
		p.lastAutoVoid = "bars"
	}
	plot := p.currentPlot("bars", offset)
	if plot == nil {
		return
	}
	rawLabels, _ := attrs.get("labels", "categories")
	var labels []string
	for _, item := range splitTopLevel(rawLabels, ",;") {
		s := strings.TrimSpace(trimMatchingQuotes(strings.TrimSpace(item)))
		if s != "" {
			labels = append(labels, s)
		}
	}
	rawValues, _ := attrs.get("values", "y", "data")
	var exprs []string
	for _, item := range splitTopLevel(rawValues, ",;") {
		s := strings.TrimSpace(item)
		if s != "" {
			exprs = append(exprs, s)
		}
	}
	label, _ := attrs.get("label", "title", "name")
	toneRaw, _ := attrs.get("tone", "color")
	plot.Bars = append(plot.Bars, BarsSpec{
		Labels:     labels,
		ValueExprs: exprs,
		Label:      strings.TrimSpace(label),
		Tone:       NormalizeTone(toneRaw, "primary"),
		Offset:     offset,
	})
}

func (p *labParser) parseDiagramSpec(attrs attrBag, offset int) *DiagramSpec {
	title, _ := attrs.get("title", "label")
	xrange := parseRangePair(attrs, "xrange", "xmin", "xmax", "-1", "1")
	yrange := parseRangePair(attrs, "yrange", "ymin", "ymax", "-1", "1")
	height, _ := attrs.getFloat(240, "height")
	if height <= 0 {
		height = 240
	}
	return &DiagramSpec{
		Title:  strings.TrimSpace(title),
		XRange: xrange,
		YRange: yrange,
		Height: height,
		Offset: offset,
	}
}

func (p *labParser) currentDiagram(tag string, offset int) *DiagramSpec {
	for i := len(p.stack) - 1; i >= 0; i-- {
		if p.stack[i].kind == contDiagram {
			return p.stack[i].diagram
		}
	}
	p.addDiag(SeverityWarning, tag, "", fmt.Sprintf("<%s> outside <Diagram> ignored", tag), offset)
	return nil
}

func (p *labParser) parseDiagramPrimitive(tag string, attrs attrBag, selfClosing bool, offset int) {
	if !selfClosing && tag != "label" {
		p.lastAutoVoid = tag
	}
	diag := p.currentDiagram(tag, offset)
	if diag == nil {
		return
	}
	dashed, _ := attrs.getBool(false, "dashed")
	muted, _ := attrs.getBool(false, "muted")
	fill, hasFill := attrs.getBool(false, "fill")
	toneRaw, _ := attrs.get("tone", "color")
	fallbackTone := "primary"
	if muted && strings.TrimSpace(toneRaw) == "" {
		fallbackTone = "muted"
	} else if (tag == "rect" || tag == "label") && strings.TrimSpace(toneRaw) == "" {
		fallbackTone = "neutral"
	}
	tone := NormalizeTone(toneRaw, fallbackTone)
	widthExpr, _ := attrs.get("width", "strokewidth")

	var prim DiagramPrimitiveSpec
	prim.Tone = tone
	prim.Dashed = dashed
	prim.Muted = muted
	prim.Fill = fill
	prim.HasFill = hasFill
	prim.WidthExpr = strings.TrimSpace(widthExpr)
	prim.Offset = offset

	switch tag {
	case "rect":
		prim.Kind = DiagramRect
		prim.XExpr, _ = attrs.get("x")
		prim.YExpr, _ = attrs.get("y")
		prim.WExpr, _ = attrs.get("w", "width")
		prim.HExpr, _ = attrs.get("h", "height")
		prim.WidthExpr = "" // on <Rect>, width aliases w rather than stroke width
		prim.Text, _ = attrs.get("label", "text")
		prim.Segments, _ = parseTextSegments(prim.Text, false)

	case "line":
		prim.Kind = DiagramLine
		prim.X1Expr, _ = attrs.get("x1")
		prim.Y1Expr, _ = attrs.get("y1")
		prim.X2Expr, _ = attrs.get("x2")
		prim.Y2Expr, _ = attrs.get("y2")
		prim.Text, _ = attrs.get("label", "text")
		prim.Segments, _ = parseTextSegments(prim.Text, false)

	case "arrow":
		prim.Kind = DiagramArrow
		prim.X1Expr, _ = attrs.get("x1")
		prim.Y1Expr, _ = attrs.get("y1")
		prim.X2Expr, _ = attrs.get("x2")
		prim.Y2Expr, _ = attrs.get("y2")
		prim.Text, _ = attrs.get("label", "text")
		prim.Segments, _ = parseTextSegments(prim.Text, false)

	case "circle":
		prim.Kind = DiagramCircle
		prim.CXExpr, _ = attrs.get("cx", "x")
		prim.CYExpr, _ = attrs.get("cy", "y")
		prim.RExpr, _ = attrs.get("r", "radius")
		prim.Text, _ = attrs.get("label", "text")
		prim.Segments, _ = parseTextSegments(prim.Text, false)

	case "arc":
		prim.Kind = DiagramArc
		prim.CXExpr, _ = attrs.get("cx", "x")
		prim.CYExpr, _ = attrs.get("cy", "y")
		prim.RExpr, _ = attrs.get("r", "radius")
		prim.StartExpr, _ = attrs.get("start", "from", "startangle")
		prim.EndExpr, _ = attrs.get("end", "to", "endangle")
		prim.Text, _ = attrs.get("label", "text")
		prim.Segments, _ = parseTextSegments(prim.Text, false)

	case "polygon":
		prim.Kind = DiagramPolygon
		rawPts, _ := attrs.get("points")
		prim.Points = parsePolygonPoints(rawPts)
		prim.Text, _ = attrs.get("label", "text")
		prim.Segments, _ = parseTextSegments(prim.Text, false)

	case "label":
		prim.Kind = DiagramLabel
		prim.XExpr, _ = attrs.get("x")
		prim.YExpr, _ = attrs.get("y")
		txt, hasTxt := attrs.get("text", "label", "value")
		atEOF := false
		if !hasTxt && !selfClosing {
			// Support <Label x="0" y="1">inner text</Label> as fallback!
			nextLT := strings.IndexByte(p.src[p.pos:], '<')
			if nextLT < 0 {
				txt = p.src[p.pos:]
				p.pos = len(p.src)
				atEOF = true
				if p.streaming {
					txt = trimIncompleteUTF8Tail(txt)
				}
			} else {
				txt = p.src[p.pos : p.pos+nextLT]
				p.pos += nextLT
				if clStart, clEnd, ok := matchImmediateCloseTag(p.src, p.pos, "label"); ok && clStart == p.pos {
					p.pos = clEnd
				}
			}
			txt = html.UnescapeString(strings.TrimSpace(txt))
		} else if !selfClosing {
			p.lastAutoVoid = "label"
		}
		prim.Text = txt
		segs, pending := parseTextSegments(txt, atEOF && p.streaming)
		prim.Segments = segs
		prim.Pending = pending
	}

	diag.Primitives = append(diag.Primitives, prim)
}

func (p *labParser) parseScene3DSpec(attrs attrBag, offset int) *Scene3DSpec {
	p.sceneSeq++
	id, _ := attrs.get("id", "name")
	id = strings.TrimSpace(id)
	if id == "" {
		id = fmt.Sprintf("scene3d_%d", p.sceneSeq)
	}
	title, _ := attrs.get("title", "label")
	az, _ := attrs.getFloat(32, "azimuth", "yaw")
	el, _ := attrs.getFloat(24, "elevation", "pitch")
	if el < -89 {
		el = -89
	} else if el > 89 {
		el = 89
	}
	height, _ := attrs.getFloat(240, "height")
	if height <= 0 {
		height = 240
	}
	return &Scene3DSpec{
		ID:        id,
		Title:     strings.TrimSpace(title),
		Azimuth:   az,
		Elevation: el,
		Height:    height,
		Offset:    offset,
	}
}

func (p *labParser) currentScene3D(tag string, offset int) *Scene3DSpec {
	for i := len(p.stack) - 1; i >= 0; i-- {
		if p.stack[i].kind == contScene3D {
			return p.stack[i].scene3d
		}
	}
	p.addDiag(SeverityWarning, tag, "", fmt.Sprintf("<%s> outside <Scene3D> ignored", tag), offset)
	return nil
}

func (p *labParser) parseMesh3DSpec(attrs attrBag, selfClosing bool, offset int) {
	if !selfClosing {
		p.lastAutoVoid = "mesh3d"
	}
	scene := p.currentScene3D("mesh3d", offset)
	if scene == nil {
		return
	}
	uRange := parseRangePair(attrs, "u", "umin", "umax", "0", "2*pi")
	vRange := parseRangePair(attrs, "v", "vmin", "vmax", "0", "pi")
	usteps, _ := attrs.getInt(24, "usteps")
	if usteps < 2 {
		usteps = 2
	} else if usteps > 256 {
		usteps = 256
	}
	vsteps, _ := attrs.getInt(18, "vsteps")
	if vsteps < 2 {
		vsteps = 2
	} else if vsteps > 256 {
		vsteps = 256
	}
	xExpr, _ := attrs.get("x")
	yExpr, _ := attrs.get("y")
	zExpr, _ := attrs.get("z")
	wireframe, _ := attrs.getBool(false, "wireframe")
	toneRaw, _ := attrs.get("tone", "color")
	label, _ := attrs.get("label", "title")
	scene.Meshes = append(scene.Meshes, Mesh3DSpec{
		UVar:      "u",
		VVar:      "v",
		URange:    uRange,
		VRange:    vRange,
		USteps:    usteps,
		VSteps:    vsteps,
		XExpr:     strings.TrimSpace(xExpr),
		YExpr:     strings.TrimSpace(yExpr),
		ZExpr:     strings.TrimSpace(zExpr),
		Wireframe: wireframe,
		Tone:      NormalizeTone(toneRaw, "primary"),
		Label:     strings.TrimSpace(label),
		Offset:    offset,
	})
}

func (p *labParser) parseCurve3DSpec(attrs attrBag, selfClosing bool, offset int) {
	if !selfClosing {
		p.lastAutoVoid = "curve3d"
	}
	scene := p.currentScene3D("curve3d", offset)
	if scene == nil {
		return
	}
	tRange := parseRangePair(attrs, "t", "from", "to", "0", "2*pi")
	steps, _ := attrs.getInt(96, "steps", "samples")
	if steps < 2 {
		steps = 2
	} else if steps > 4096 {
		steps = 4096
	}
	xExpr, _ := attrs.get("x")
	yExpr, _ := attrs.get("y")
	zExpr, _ := attrs.get("z")
	dashed, _ := attrs.getBool(false, "dashed")
	toneRaw, _ := attrs.get("tone", "color")
	label, _ := attrs.get("label", "title")
	scene.Curves = append(scene.Curves, Curve3DSpec{
		TVar:   "t",
		TRange: tRange,
		Steps:  steps,
		XExpr:  strings.TrimSpace(xExpr),
		YExpr:  strings.TrimSpace(yExpr),
		ZExpr:  strings.TrimSpace(zExpr),
		Dashed: dashed,
		Tone:   NormalizeTone(toneRaw, "primary"),
		Label:  strings.TrimSpace(label),
		Offset: offset,
	})
}

func (p *labParser) parsePoint3DSpec(attrs attrBag, selfClosing bool, offset int) {
	if !selfClosing {
		p.lastAutoVoid = "point3d"
	}
	scene := p.currentScene3D("point3d", offset)
	if scene == nil {
		return
	}
	xExpr, _ := attrs.get("x")
	yExpr, _ := attrs.get("y")
	zExpr, _ := attrs.get("z")
	label, _ := attrs.get("label", "text")
	label = strings.TrimSpace(label)
	segs, _ := parseTextSegments(label, false)
	toneRaw, _ := attrs.get("tone", "color")
	scene.Points = append(scene.Points, Point3DSpec{
		XExpr:    strings.TrimSpace(xExpr),
		YExpr:    strings.TrimSpace(yExpr),
		ZExpr:    strings.TrimSpace(zExpr),
		Label:    label,
		Segments: segs,
		Tone:     NormalizeTone(toneRaw, "primary"),
		Offset:   offset,
	})
}

func (p *labParser) parseArrow3DSpec(attrs attrBag, selfClosing bool, offset int) {
	if !selfClosing {
		p.lastAutoVoid = "arrow3d"
	}
	scene := p.currentScene3D("arrow3d", offset)
	if scene == nil {
		return
	}
	x1, _ := attrs.get("x1")
	y1, _ := attrs.get("y1")
	z1, _ := attrs.get("z1")
	x2, _ := attrs.get("x2")
	y2, _ := attrs.get("y2")
	z2, _ := attrs.get("z2")
	label, _ := attrs.get("label", "text")
	label = strings.TrimSpace(label)
	segs, _ := parseTextSegments(label, false)
	toneRaw, _ := attrs.get("tone", "color")
	dashed, _ := attrs.getBool(false, "dashed")
	scene.Arrows = append(scene.Arrows, Arrow3DSpec{
		X1Expr:   strings.TrimSpace(x1),
		Y1Expr:   strings.TrimSpace(y1),
		Z1Expr:   strings.TrimSpace(z1),
		X2Expr:   strings.TrimSpace(x2),
		Y2Expr:   strings.TrimSpace(y2),
		Z2Expr:   strings.TrimSpace(z2),
		Label:    label,
		Segments: segs,
		Tone:     NormalizeTone(toneRaw, "primary"),
		Dashed:   dashed,
		Offset:   offset,
	})
}

func parseRangePair(attrs attrBag, pairAttr, minAttr, maxAttr, defLo, defHi string) [2]string {
	if raw, ok := attrs.get(pairAttr); ok && strings.TrimSpace(raw) != "" {
		parts := splitTopLevel(raw, ",;")
		if len(parts) >= 2 {
			lo := strings.TrimSpace(parts[0])
			hi := strings.TrimSpace(parts[1])
			if lo != "" && hi != "" {
				return [2]string{lo, hi}
			}
		}
	}
	lo, okLo := attrs.get(minAttr)
	hi, okHi := attrs.get(maxAttr)
	if !okLo || strings.TrimSpace(lo) == "" {
		lo = defLo
	}
	if !okHi || strings.TrimSpace(hi) == "" {
		hi = defHi
	}
	return [2]string{strings.TrimSpace(lo), strings.TrimSpace(hi)}
}

// parsePolygonPoints parses "x1,y1; x2,y2; x3,y3" as well as SVG-style "0,0 1,0 0.5,1"
// or flat comma pairs "x1, y1, x2, y2, x3, y3", respecting parentheses inside expressions.
func parsePolygonPoints(raw string) [][2]string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	var out [][2]string
	if strings.Contains(s, ";") {
		for _, item := range splitTopLevel(s, ";") {
			coords := splitTopLevel(item, ",")
			if len(coords) >= 2 {
				x := strings.TrimSpace(coords[0])
				y := strings.TrimSpace(coords[1])
				if x != "" && y != "" {
					out = append(out, [2]string{x, y})
				}
			}
		}
		return out
	}
	// Check space-separated pairs like "0,0 1,0 0.5,1"
	wsTokens := splitTopLevelWhitespace(s)
	if len(wsTokens) >= 2 {
		allPairs := true
		var candidate [][2]string
		for _, tok := range wsTokens {
			coords := splitTopLevel(tok, ",")
			if len(coords) != 2 {
				allPairs = false
				break
			}
			x := strings.TrimSpace(coords[0])
			y := strings.TrimSpace(coords[1])
			if x == "" || y == "" {
				allPairs = false
				break
			}
			candidate = append(candidate, [2]string{x, y})
		}
		if allPairs {
			return candidate
		}
	}
	// Fallback: even-length comma list "x1, y1, x2, y2, ..."
	flat := splitTopLevel(s, ",")
	for i := 0; i+1 < len(flat); i += 2 {
		x := strings.TrimSpace(flat[i])
		y := strings.TrimSpace(flat[i+1])
		if x != "" && y != "" {
			out = append(out, [2]string{x, y})
		}
	}
	return out
}

// splitTopLevel splits s on any delimiter byte in delims that occurs outside
// parentheses (...), brackets [...], braces {...}, and quotes "..." / '...'.
func splitTopLevel(s string, delims string) []string {
	if s == "" {
		return nil
	}
	var out []string
	depth := 0
	var quote byte
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 && strings.IndexByte(delims, c) >= 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

func splitTopLevelWhitespace(s string) []string {
	var out []string
	depth := 0
	var quote byte
	start := -1
	for i := 0; i < len(s); i++ {
		c := s[i]
		isWS := c == ' ' || c == '\t' || c == '\n' || c == '\r'
		if quote == 0 && depth == 0 && isWS {
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
		if quote != 0 {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

func findCaseInsensitiveCloseTag(src string, from int, tagLower string) (closeStart, closeEnd int, found bool) {
	n := len(src)
	tLen := len(tagLower)
	for i := from; i+2+tLen <= n; i++ {
		if src[i] != '<' || src[i+1] != '/' {
			continue
		}
		if !strings.EqualFold(src[i+2:i+2+tLen], tagLower) {
			continue
		}
		j := i + 2 + tLen
		for j < n && (src[j] == ' ' || src[j] == '\t' || src[j] == '\n' || src[j] == '\r') {
			j++
		}
		if j < n && src[j] == '>' {
			return i, j + 1, true
		}
	}
	return 0, 0, false
}

func matchImmediateCloseTag(src string, at int, tagLower string) (closeStart, closeEnd int, ok bool) {
	n := len(src)
	tLen := len(tagLower)
	if at+2+tLen >= n || src[at] != '<' || src[at+1] != '/' {
		return 0, 0, false
	}
	if !strings.EqualFold(src[at+2:at+2+tLen], tagLower) {
		return 0, 0, false
	}
	j := at + 2 + tLen
	for j < n && (src[j] == ' ' || src[j] == '\t' || src[j] == '\n' || src[j] == '\r') {
		j++
	}
	if j < n && src[j] == '>' {
		return at, j + 1, true
	}
	return 0, 0, false
}

// holdBackTrailingTagFragment strips an unclosed trailing `<`, `</`, or `</Te`
// at EOF inside streaming <Text> so closing tag bytes never flash as prose.
func holdBackTrailingTagFragment(s string) (string, int) {
	lastLT := strings.LastIndexByte(s, '<')
	if lastLT < 0 {
		return s, 0
	}
	tail := s[lastLT:]
	if strings.ContainsRune(tail, '>') {
		return s, 0
	}
	if tail == "<" || tail == "</" || tail == "<!" || tail == "<!-" {
		return s[:lastLT], len(tail)
	}
	if strings.HasPrefix(tail, "</") && len(tail) > 2 && isTagNameStartByte(tail[2]) {
		return s[:lastLT], len(tail)
	}
	if len(tail) > 1 && isTagNameStartByte(tail[1]) {
		return s[:lastLT], len(tail)
	}
	return s, 0
}

// trimIncompleteUTF8Tail strips 1-3 incomplete trailing multi-byte UTF-8 continuation
// bytes at EOF while streaming so mid-rune splits never flash replacement characters.
func trimIncompleteUTF8Tail(s string) string {
	n := len(s)
	if n == 0 || utf8.ValidString(s) {
		return s
	}
	// Check last 1..3 bytes for an incomplete multi-byte rune at the end.
	for back := 1; back <= 3 && back <= n; back++ {
		idx := n - back
		b := s[idx]
		if b < 0x80 {
			break
		}
		if utf8.RuneStart(b) {
			r, size := utf8.DecodeRuneInString(s[idx:])
			if r == utf8.RuneError && size == 1 {
				return s[:idx]
			}
			break
		}
	}
	return s
}

// parseTextSegments splits text into literal runs (preserving $TeX$ and $$TeX$$
// braces untouched!) and {expr} inline expression segments.
func parseTextSegments(raw string, streamingAtEOF bool) ([]TextSegment, bool) {
	if raw == "" {
		return nil, false
	}
	var segs []TextSegment
	var lit strings.Builder
	flushLit := func() {
		if lit.Len() > 0 {
			segs = append(segs, TextSegment{IsExpr: false, Text: lit.String()})
			lit.Reset()
		}
	}

	n := len(raw)
	i := 0
	for i < n {
		c := raw[i]

		// Preserve $...$ and $$...$$ TeX spans verbatim so \frac{a}{b} or \theta_{i}
		// braces are never mistaken for {expr} interpolations.
		if c == '$' {
			if i+1 < n && raw[i+1] == '$' {
				end := i + 2
				for end+1 < n {
					if raw[end] == '\\' {
						end += 2
						continue
					}
					if raw[end] == '$' && raw[end+1] == '$' {
						end += 2
						break
					}
					end++
				}
				if end > n {
					end = n
				}
				lit.WriteString(raw[i:end])
				i = end
				continue
			}
			// Single-$ inline math (only if not followed solely by whitespace+digit currency like "$100 and $200"?
			// Actually even in "$TeX$", scanning until next unescaped '$' on same paragraph preserves TeX braces.)
			end := i + 1
			foundClose := false
			for end < n {
				if raw[end] == '\\' && end+1 < n {
					end += 2
					continue
				}
				if raw[end] == '$' {
					end++
					foundClose = true
					break
				}
				end++
			}
			if foundClose || streamingAtEOF {
				lit.WriteString(raw[i:end])
				i = end
				continue
			}
		}

		// Escaped brace \{ or \} outside $TeX$
		if c == '\\' && i+1 < n && (raw[i+1] == '{' || raw[i+1] == '}' || raw[i+1] == '$') {
			// Note: keep \$ intact if needed, or unescape \{ and \}
			if raw[i+1] == '{' || raw[i+1] == '}' {
				lit.WriteByte(raw[i+1])
				i += 2
				continue
			}
		}

		if c == '{' {
			// Double "{{" escapes to literal "{"
			if i+1 < n && raw[i+1] == '{' {
				lit.WriteByte('{')
				i += 2
				continue
			}
			j := i + 1
			depth := 1
			var quote byte
			for j < n && depth > 0 {
				ch := raw[j]
				if quote != 0 {
					if ch == '\\' && j+1 < n {
						j += 2
						continue
					}
					if ch == quote {
						quote = 0
					}
					j++
					continue
				}
				if ch == '"' || ch == '\'' {
					quote = ch
					j++
					continue
				}
				if ch == '{' {
					depth++
				} else if ch == '}' {
					depth--
					if depth == 0 {
						break
					}
				}
				j++
			}
			if depth > 0 {
				// Unclosed {expr at EOF
				if streamingAtEOF {
					flushLit()
					return segs, true
				}
				lit.WriteString(raw[i:])
				break
			}
			exprStr := strings.TrimSpace(raw[i+1 : j])
			// Guard against accidental TeX-like empty or non-expression braces
			if exprStr != "" && !looksLikeBareTeXGroup(raw, i) {
				flushLit()
				segs = append(segs, TextSegment{IsExpr: true, Text: exprStr})
			} else {
				lit.WriteString(raw[i : j+1])
			}
			i = j + 1
			continue
		}

		if c == '}' && i+1 < n && raw[i+1] == '}' {
			lit.WriteByte('}')
			i += 2
			continue
		}

		lit.WriteByte(c)
		i++
	}
	flushLit()
	return segs, false
}

// looksLikeBareTeXGroup protects un-dollar-fenced TeX commands like \frac{a}{b} or \theta_{i}.
func looksLikeBareTeXGroup(s string, braceIdx int) bool {
	if braceIdx <= 0 {
		return false
	}
	prev := s[braceIdx-1]
	if prev == '_' || prev == '^' {
		// Check if preceded by backslash macro like \theta_{i}
		k := braceIdx - 2
		for k >= 0 && unicode.IsLetter(rune(s[k])) {
			k--
		}
		if k >= 0 && s[k] == '\\' {
			return true
		}
	}
	// Check \cmd{...}
	k := braceIdx - 1
	if unicode.IsLetter(rune(s[k])) {
		for k >= 0 && unicode.IsLetter(rune(s[k])) {
			k--
		}
		if k >= 0 && s[k] == '\\' {
			return true
		}
	}
	return false
}
