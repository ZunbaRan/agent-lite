package slidescore

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// Widescreen 16:9 slide size: 1920x1080 px * 6350 EMU/px = 12192000 x 6858000 EMU (13.333" x 7.5").
	pptxSlideWidthPx   = 1920.0
	pptxSlideHeightPx  = 1080.0
	pptxEMUPerPx       = 6350.0
	pptxSlideWidthEMU  = 12192000
	pptxSlideHeightEMU = 6858000
)

// ExportPPTX builds a widescreen 16:9 PowerPoint / WPS / Keynote compatible OOXML `.pptx`
// archive from a `slides` artifact directory in 100% pure Go (`CGO_ENABLED=0`, stdlib only).
func ExportPPTX(absRoot string) (fileName string, data []byte, err error) {
	if strings.TrimSpace(absRoot) == "" {
		return "", nil, errors.New("absRoot is required")
	}
	absRoot, err = filepath.Abs(absRoot)
	if err != nil {
		return "", nil, err
	}

	deckPath := filepath.Join(absRoot, filepath.FromSlash(MarkerRelPath))
	deckRaw, err := os.ReadFile(deckPath)
	if err != nil {
		return "", nil, fmt.Errorf("read %s: %w", MarkerRelPath, err)
	}
	var deckObj map[string]any
	if err := json.Unmarshal(deckRaw, &deckObj); err != nil {
		return "", nil, fmt.Errorf("parse %s: %w", MarkerRelPath, err)
	}

	title := ReadTitle(absRoot)
	fileName = sanitizeExportFileName(title) + ".pptx"

	// Collect existing project files for slide resolution
	projDir := filepath.Join(absRoot, "project")
	existing := map[string]bool{}
	_ = filepath.WalkDir(projDir, func(full string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		if rel, rerr := filepath.Rel(projDir, full); rerr == nil {
			existing[filepath.ToSlash(rel)] = true
		}
		return nil
	})

	entries, _ := resolveDeckSlides(deckObj, existing)
	if len(entries) == 0 {
		// Fallback: scan `project/slides/*.html` sorted alphabetically
		slidesDir := filepath.Join(projDir, "slides")
		if dirEnts, derr := os.ReadDir(slidesDir); derr == nil {
			for _, de := range dirEnts {
				if !de.IsDir() && strings.HasSuffix(strings.ToLower(de.Name()), ".html") {
					id := strings.TrimSuffix(de.Name(), filepath.Ext(de.Name()))
					entries = append(entries, SlideEntry{ID: id, File: "slides/" + de.Name()})
				}
			}
			sort.Slice(entries, func(i, j int) bool { return entries[i].File < entries[j].File })
		}
	}
	if len(entries) == 0 {
		// Always emit at least 1 blank title slide so PowerPoint never rejects an empty sldIdLst
		entries = []SlideEntry{{ID: "cover", Title: title}}
	}

	sharedCSS := ""
	if rawCSS, rerr := os.ReadFile(filepath.Join(projDir, "deck.css")); rerr == nil {
		sharedCSS = string(rawCSS)
	}

	var parsedSlides []pptxSlideModel
	var mediaAssets []pptxMediaAsset
	mediaByKey := map[string]int{}

	allocMedia := func(key, ext string, raw []byte) (int, int, int) {
		if idx, ok := mediaByKey[key]; ok {
			m := mediaAssets[idx]
			return m.index, m.widthPx, m.heightPx
		}
		wPx, hPx := decodeImageDimensions(raw)
		idx := len(mediaAssets) + 1
		asset := pptxMediaAsset{
			index:    idx,
			fileName: fmt.Sprintf("image%d.%s", idx, ext),
			ext:      ext,
			data:     raw,
			widthPx:  wPx,
			heightPx: hPx,
		}
		mediaByKey[key] = len(mediaAssets)
		mediaAssets = append(mediaAssets, asset)
		return idx, wPx, hPx
	}

	for i, entry := range entries {
		var slideHTML string
		if entry.File != "" && !hasTraversalSegment(entry.File) {
			if rawHTML, rerr := os.ReadFile(filepath.Join(projDir, filepath.FromSlash(entry.File))); rerr == nil {
				slideHTML = string(rawHTML)
			}
		}
		if strings.TrimSpace(slideHTML) == "" {
			fallbackTitle := entry.Title
			if fallbackTitle == "" {
				fallbackTitle = fmt.Sprintf("%s (%d)", title, i+1)
			}
			slideHTML = fmt.Sprintf(`<section><h1>%s</h1></section>`, escapeHTMLText(fallbackTitle))
		}
		model := extractSlideModel(absRoot, slideHTML, sharedCSS, allocMedia)
		parsedSlides = append(parsedSlides, model)
	}

	archiveBytes, err := buildPPTXZip(title, parsedSlides, mediaAssets)
	if err != nil {
		return "", nil, err
	}
	return fileName, archiveBytes, nil
}

func sanitizeExportFileName(title string) string {
	s := strings.TrimSpace(title)
	if s == "" {
		return "presentation"
	}
	s = strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '\x00', '\n', '\r', '\t':
			return '-'
		default:
			return r
		}
	}, s)
	s = strings.Trim(s, " .-")
	if s == "" {
		return "presentation"
	}
	return s
}

func decodeImageDimensions(raw []byte) (int, int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 640, 400
	}
	return cfg.Width, cfg.Height
}

// ---------- Tolerant Pure-Go HTML5 Mini-DOM Parser ----------

type htmlNode struct {
	tag      string // lowercase tag name, or "" for text node
	text     string
	attrs    map[string]string
	children []*htmlNode
}

var htmlVoidTags = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

func parseHTMLTree(src string) *htmlNode {
	root := &htmlNode{tag: "root"}
	stack := []*htmlNode{root}

	cur := func() *htmlNode { return stack[len(stack)-1] }

	i := 0
	n := len(src)
	for i < n {
		lt := strings.IndexByte(src[i:], '<')
		if lt < 0 {
			txt := html.UnescapeString(src[i:])
			if txt != "" {
				cur().children = append(cur().children, &htmlNode{text: txt})
			}
			break
		}
		if lt > 0 {
			txt := html.UnescapeString(src[i : i+lt])
			if txt != "" {
				cur().children = append(cur().children, &htmlNode{text: txt})
			}
			i += lt
		}

		// Comment `<!-- ... -->`
		if strings.HasPrefix(src[i:], "<!--") {
			end := strings.Index(src[i+4:], "-->")
			if end < 0 {
				break
			}
			i += 4 + end + 3
			continue
		}
		// Doctype or declaration `<!...>` or `<?...?>`
		if strings.HasPrefix(src[i:], "<!") || strings.HasPrefix(src[i:], "<?") {
			gt := strings.IndexByte(src[i:], '>')
			if gt < 0 {
				break
			}
			i += gt + 1
			continue
		}
		// Closing tag `</tag>`
		if strings.HasPrefix(src[i:], "</") {
			gt := strings.IndexByte(src[i+2:], '>')
			if gt < 0 {
				break
			}
			closeTag := strings.ToLower(strings.TrimSpace(src[i+2 : i+2+gt]))
			i += 2 + gt + 1
			for idx := len(stack) - 1; idx >= 1; idx-- {
				if stack[idx].tag == closeTag {
					stack = stack[:idx]
					break
				}
			}
			continue
		}

		// Opening tag `<tag attr="val" ...>`
		tagEnd, selfClose, tagName, attrs := scanOpenTag(src, i)
		if tagEnd <= i || tagName == "" {
			// Literal `<` in text
			cur().children = append(cur().children, &htmlNode{text: "<"})
			i++
			continue
		}
		i = tagEnd

		node := &htmlNode{tag: tagName, attrs: attrs}
		cur().children = append(cur().children, node)

		if selfClose || htmlVoidTags[tagName] {
			continue
		}
		// Raw text elements: `<style>` and `<script>`
		if tagName == "style" || tagName == "script" {
			closeMarker := "</" + tagName
			lowerRest := strings.ToLower(src[i:])
			cPos := strings.Index(lowerRest, closeMarker)
			if cPos < 0 {
				node.children = append(node.children, &htmlNode{text: src[i:]})
				break
			}
			node.children = append(node.children, &htmlNode{text: src[i : i+cPos]})
			i += cPos
			if gt := strings.IndexByte(src[i:], '>'); gt >= 0 {
				i += gt + 1
			}
			continue
		}
		stack = append(stack, node)
	}
	return root
}

func scanOpenTag(src string, start int) (nextPos int, selfClose bool, tagName string, attrs map[string]string) {
	n := len(src)
	i := start + 1
	for i < n && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r') {
		i++
	}
	nameStart := i
	for i < n {
		c := src[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == ':' || c == '_' {
			i++
		} else {
			break
		}
	}
	if i == nameStart {
		return start, false, "", nil
	}
	tagName = strings.ToLower(src[nameStart:i])
	attrs = map[string]string{}

	for i < n {
		for i < n && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r') {
			i++
		}
		if i >= n {
			break
		}
		if src[i] == '>' {
			return i + 1, selfClose, tagName, attrs
		}
		if src[i] == '/' && i+1 < n && src[i+1] == '>' {
			return i + 2, true, tagName, attrs
		}
		// Attribute name
		aStart := i
		for i < n && src[i] != '=' && src[i] != '>' && src[i] != ' ' && src[i] != '\t' && src[i] != '\n' && src[i] != '\r' && !(src[i] == '/' && i+1 < n && src[i+1] == '>') {
			i++
		}
		if i == aStart {
			i++
			continue
		}
		aName := strings.ToLower(src[aStart:i])
		for i < n && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r') {
			i++
		}
		if i < n && src[i] == '=' {
			i++
			for i < n && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r') {
				i++
			}
			if i < n && (src[i] == '"' || src[i] == '\'') {
				quote := src[i]
				i++
				vStart := i
				for i < n && src[i] != quote {
					i++
				}
				attrs[aName] = html.UnescapeString(src[vStart:i])
				if i < n && src[i] == quote {
					i++
				}
			} else {
				vStart := i
				for i < n && src[i] != '>' && src[i] != ' ' && src[i] != '\t' && src[i] != '\n' && src[i] != '\r' {
					i++
				}
				attrs[aName] = html.UnescapeString(src[vStart:i])
			}
		} else {
			attrs[aName] = ""
		}
	}
	return n, selfClose, tagName, attrs
}

// ---------- Lightweight CSS Property & Color Extraction ----------

type cssSheet struct {
	vars  map[string]string
	rules []cssRule
}

type cssRule struct {
	selectors []string
	props     map[string]string
}

var cssCommentRe = regexp.MustCompile(`/\*[\s\S]*?\*/`)
var hexInStringRe = regexp.MustCompile(`#([0-9a-fA-F]{6}|[0-9a-fA-F]{3})\b`)
var rgbFuncRe = regexp.MustCompile(`rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)`)
var cssVarFuncRe = regexp.MustCompile(`var\(\s*(--[a-zA-Z0-9_-]+)(?:\s*,\s*([^)]+))?\)`)

func parseCSSSheet(cssTexts ...string) cssSheet {
	sh := cssSheet{vars: map[string]string{}}
	for _, raw := range cssTexts {
		cleaned := cssCommentRe.ReplaceAllString(raw, "")
		pos := 0
		for pos < len(cleaned) {
			openIdx := strings.IndexByte(cleaned[pos:], '{')
			if openIdx < 0 {
				break
			}
			selPart := strings.TrimSpace(cleaned[pos : pos+openIdx])
			pos += openIdx + 1
			depth := 1
			bodyStart := pos
			for pos < len(cleaned) && depth > 0 {
				if cleaned[pos] == '{' {
					depth++
				} else if cleaned[pos] == '}' {
					depth--
				}
				pos++
			}
			body := cleaned[bodyStart : pos-1]
			if strings.HasPrefix(selPart, "@") {
				continue
			}
			props := parseStyleMap(body)
			for k, v := range props {
				if strings.HasPrefix(k, "--") {
					sh.vars[k] = v
				}
			}
			var sels []string
			for _, s := range strings.Split(selPart, ",") {
				s = strings.TrimSpace(s)
				if s != "" {
					sels = append(sels, s)
				}
			}
			if len(sels) > 0 && len(props) > 0 {
				sh.rules = append(sh.rules, cssRule{selectors: sels, props: props})
			}
		}
	}
	return sh
}

func parseStyleMap(declText string) map[string]string {
	out := map[string]string{}
	for _, item := range strings.Split(declText, ";") {
		colon := strings.IndexByte(item, ':')
		if colon <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(item[:colon]))
		v := strings.TrimSpace(item[colon+1:])
		v = strings.TrimSuffix(v, "!important")
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	return out
}

func (sh cssSheet) resolveValue(val string) string {
	out := val
	for step := 0; step < 4; step++ {
		if !strings.Contains(out, "var(") {
			break
		}
		out = cssVarFuncRe.ReplaceAllStringFunc(out, func(match string) string {
			sub := cssVarFuncRe.FindStringSubmatch(match)
			if len(sub) < 2 {
				return match
			}
			if v, ok := sh.vars[sub[1]]; ok {
				return v
			}
			if len(sub) >= 3 && strings.TrimSpace(sub[2]) != "" {
				return strings.TrimSpace(sub[2])
			}
			return ""
		})
	}
	return strings.TrimSpace(out)
}

func (sh cssSheet) computedProps(n *htmlNode) map[string]string {
	merged := map[string]string{}
	id := n.attrs["id"]
	classes := strings.Fields(n.attrs["class"])

	matchesSelector := func(sel string) bool {
		// Check last simple compound selector (e.g. `section.slide-cover` or `.kpi-card` or `#cover`)
		parts := strings.Fields(sel)
		if len(parts) == 0 {
			return false
		}
		last := parts[len(parts)-1]
		if strings.Contains(last, ":") {
			return false
		}
		if last == n.tag {
			return true
		}
		if id != "" && (last == "#"+id || last == n.tag+"#"+id) {
			return true
		}
		for _, cl := range classes {
			if last == "."+cl || last == n.tag+"."+cl {
				return true
			}
		}
		return false
	}

	for _, r := range sh.rules {
		for _, sel := range r.selectors {
			if matchesSelector(sel) {
				for k, v := range r.props {
					if !strings.HasPrefix(k, "--") {
						merged[k] = sh.resolveValue(v)
					}
				}
				break
			}
		}
	}
	if inline := n.attrs["style"]; inline != "" {
		for k, v := range parseStyleMap(inline) {
			merged[k] = sh.resolveValue(v)
		}
	}
	return merged
}

// parseCSSHex6 extracts a 6-digit uppercase RRGGBB hex color (without `#`) from CSS color / background strings.
func parseCSSHex6(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, "transparent") || strings.EqualFold(s, "none") {
		return "", false
	}
	// Named basic colors
	switch strings.ToLower(s) {
	case "white":
		return "FFFFFF", true
	case "black":
		return "000000", true
	}
	if m := hexInStringRe.FindStringSubmatch(s); len(m) == 2 {
		h := strings.ToUpper(m[1])
		if len(h) == 3 {
			return string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]}), true
		}
		return h, true
	}
	if m := rgbFuncRe.FindStringSubmatch(s); len(m) == 4 {
		r, _ := strconv.Atoi(m[1])
		g, _ := strconv.Atoi(m[2])
		b, _ := strconv.Atoi(m[3])
		r = max(0, min(255, r))
		g = max(0, min(255, g))
		b = max(0, min(255, b))
		return fmt.Sprintf("%02X%02X%02X", r, g, b), true
	}
	return "", false
}

func isDarkHex6(hex6 string) bool {
	if len(hex6) != 6 {
		return false
	}
	v, err := strconv.ParseUint(hex6, 16, 32)
	if err != nil {
		return false
	}
	r := float64((v>>16)&0xFF) / 255.0
	g := float64((v>>8)&0xFF) / 255.0
	b := float64(v&0xFF) / 255.0
	lum := 0.2126*r + 0.7152*g + 0.0722*b
	return lum < 0.42
}

func parsePxValue(raw string, refPx float64) (float64, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return 0, false
	}
	if strings.HasSuffix(s, "px") {
		v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, "px")), 64)
		return v, err == nil
	}
	if strings.HasSuffix(s, "rem") || strings.HasSuffix(s, "em") {
		num := strings.TrimSuffix(strings.TrimSuffix(s, "rem"), "em")
		v, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
		return v * 16.0, err == nil
	}
	if strings.HasSuffix(s, "pt") {
		v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, "pt")), 64)
		return v * (4.0 / 3.0), err == nil
	}
	if strings.HasSuffix(s, "%") && refPx > 0 {
		v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, "%")), 64)
		return refPx * (v / 100.0), err == nil
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil
}

// ---------- Slide Visual Shape Intermediate Representation ----------

type pptxMediaAsset struct {
	index    int
	fileName string
	ext      string
	data     []byte
	widthPx  int
	heightPx int
}

type pptxTextRun struct {
	text      string
	bold      bool
	italic    bool
	code      bool
	colorHex6 string
	fontPt    float64
}

type pptxParagraph struct {
	runs      []pptxTextRun
	align     string // "l" | "ctr" | "r"
	bullet    bool
	ordered   bool
	spaceAfterPt float64
}

type pptxShapeKind int

const (
	shapeTextBox pptxShapeKind = iota
	shapeTable
	shapePicture
)

type pptxShape struct {
	kind       pptxShapeKind
	name       string
	xPx, yPx   float64
	wPx, hPx   float64
	fillHex6   string
	borderHex6 string
	rounded    bool
	paragraphs []pptxParagraph
	tableRows  [][][]pptxTextRun // rows -> cols -> runs
	tableBgHex string
	tableInk   string
	mediaIdx   int
}

type pptxSlideModel struct {
	bgHex6     string
	defaultInk string
	mutedInk   string
	accentInk  string
	shapes     []pptxShape
}

type layoutBox struct {
	x, y, w float64
}

func extractSlideModel(absRoot, slideHTML, sharedCSS string, allocMedia func(key, ext string, raw []byte) (int, int, int)) pptxSlideModel {
	tree := parseHTMLTree(slideHTML)

	// Collect inline `<style>` blocks
	var inlineStyles []string
	var collectStyles func(n *htmlNode)
	collectStyles = func(n *htmlNode) {
		if n.tag == "style" {
			var sb strings.Builder
			for _, c := range n.children {
				sb.WriteString(c.text)
			}
			inlineStyles = append(inlineStyles, sb.String())
			return
		}
		for _, c := range n.children {
			collectStyles(c)
		}
	}
	collectStyles(tree)

	allCSS := append([]string{sharedCSS}, inlineStyles...)
	sheet := parseCSSSheet(allCSS...)

	// Find root `<section>` or `<body>`
	slideRoot := findFirstTag(tree, "section")
	if slideRoot == nil {
		slideRoot = findFirstTag(tree, "body")
	}
	if slideRoot == nil {
		slideRoot = tree
	}

	rootProps := sheet.computedProps(slideRoot)
	bgHex := "F8F9FC"
	if h, ok := firstHexFromProps(rootProps, "background-color", "background"); ok {
		bgHex = h
	}
	dark := isDarkHex6(bgHex)
	defaultInk := "17191F"
	mutedInk := "525866"
	accentInk := "2952B3"
	if dark {
		defaultInk = "F4F6FB"
		mutedInk = "B2B9CC"
		accentInk = "96B5EE"
	}
	if h, ok := firstHexFromProps(rootProps, "color"); ok {
		defaultInk = h
	}

	model := pptxSlideModel{
		bgHex6:     bgHex,
		defaultInk: defaultInk,
		mutedInk:   mutedInk,
		accentInk:  accentInk,
	}

	isCenteredCover := strings.Contains(slideRoot.attrs["class"], "cover") ||
		strings.EqualFold(rootProps["text-align"], "center")

	curY := 84.0
	if isCenteredCover {
		curY = 200.0
	}
	mainBox := layoutBox{x: 112, y: curY, w: 1696}

	var walkBlock func(n *htmlNode, box layoutBox, curTop *float64, inheritedInk string, inheritedAlign string)
	walkBlock = func(n *htmlNode, box layoutBox, curTop *float64, inheritedInk string, inheritedAlign string) {
		if n == nil {
			return
		}
		if n.tag == "style" || n.tag == "script" || n.tag == "aside" || n.tag == "head" || n.tag == "meta" || n.tag == "link" || n.tag == "title" {
			return
		}
		if n.tag == "" {
			txt := collapseWS(n.text)
			if txt != "" {
				h := estimateTextHeightPx(txt, 22, box.w)
				model.shapes = append(model.shapes, pptxShape{
					kind: shapeTextBox,
					name: "Text",
					xPx:  box.x, yPx: *curTop, wPx: box.w, hPx: h,
					paragraphs: []pptxParagraph{{
						align: inheritedAlign,
						runs:  []pptxTextRun{{text: txt, colorHex6: inheritedInk, fontPt: 16.5}},
					}},
				})
				*curTop += h + 14
			}
			return
		}

		props := sheet.computedProps(n)
		if strings.EqualFold(props["display"], "none") {
			return
		}

		ink := inheritedInk
		if cHex, ok := firstHexFromProps(props, "color"); ok {
			ink = cHex
		}
		align := inheritedAlign
		switch strings.ToLower(props["text-align"]) {
		case "center":
			align = "ctr"
		case "right", "end":
			align = "r"
		case "left", "start":
			align = "l"
		}

		// Handle explicit `position: absolute` box coordinates when present
		curBox := box
		localTop := curTop
		isAbs := strings.EqualFold(props["position"], "absolute")
		var absY float64
		if isAbs {
			ax, hasX := parsePxValue(props["left"], pptxSlideWidthPx)
			ay, hasY := parsePxValue(props["top"], pptxSlideHeightPx)
			aw, hasW := parsePxValue(props["width"], pptxSlideWidthPx)
			if hasX || hasY {
				if !hasX {
					ax = box.x
				}
				if !hasY {
					ay = *curTop
				}
				if !hasW || aw <= 20 {
					aw = min(box.w, pptxSlideWidthPx-ax-80)
				}
				curBox = layoutBox{x: ax, y: ay, w: aw}
				absY = ay
				localTop = &absY
			} else {
				isAbs = false
			}
		}

		switch n.tag {
		case "img":
			src := strings.TrimSpace(n.attrs["src"])
			if rawImg, ext, key, ok := loadSlideImageBytes(absRoot, src); ok {
				mIdx, natW, natH := allocMedia(key, ext, rawImg)
				targetW := min(curBox.w, float64(natW))
				if wProp, ok := parsePxValue(props["width"], curBox.w); ok && wProp > 16 {
					targetW = min(curBox.w, wProp)
				} else if wAttr, ok := parsePxValue(n.attrs["width"], curBox.w); ok && wAttr > 16 {
					targetW = min(curBox.w, wAttr)
				}
				if targetW > 860 && curBox.w > 900 {
					targetW = 720
				}
				aspect := float64(natH) / math.Max(1, float64(natW))
				targetH := targetW * aspect
				if hProp, ok := parsePxValue(props["height"], pptxSlideHeightPx); ok && hProp > 16 {
					targetH = hProp
				}
				maxAvailH := math.Max(140, pptxSlideHeightPx-*localTop-72)
				if targetH > maxAvailH {
					scale := maxAvailH / targetH
					targetH = maxAvailH
					targetW *= scale
				}
				imgX := curBox.x
				if align == "ctr" {
					imgX = curBox.x + (curBox.w-targetW)/2
				}
				model.shapes = append(model.shapes, pptxShape{
					kind:     shapePicture,
					name:     "Picture",
					xPx:      imgX,
					yPx:      *localTop,
					wPx:      math.Max(48, targetW),
					hPx:      math.Max(48, targetH),
					mediaIdx: mIdx,
				})
				if !isAbs {
					*localTop += targetH + 22
				}
			}
			return

		case "table":
			rows := extractHTMLTableRows(n, sheet, ink, model.accentInk)
			if len(rows) > 0 {
				rowH := 52.0
				tblH := float64(len(rows))*rowH + 12
				tblBg := "FFFFFF"
				if dark {
					tblBg = "1F2433"
				}
				model.shapes = append(model.shapes, pptxShape{
					kind:       shapeTable,
					name:       "Table",
					xPx:        curBox.x,
					yPx:        *localTop,
					wPx:        curBox.w,
					hPx:        tblH,
					tableRows:  rows,
					tableBgHex: tblBg,
					tableInk:   ink,
				})
				if !isAbs {
					*localTop += tblH + 26
				}
			}
			return

		case "ul", "ol":
			ordered := n.tag == "ol"
			var paras []pptxParagraph
			fontPx := 22.0
			if fp, ok := parsePxValue(props["font-size"], 22); ok && fp >= 12 {
				fontPx = fp
			}
			fontPt := pxToPt(fontPx)
			totalH := 16.0
			for _, c := range n.children {
				if c.tag != "li" {
					continue
				}
				liProps := sheet.computedProps(c)
				liInk := ink
				if h, ok := firstHexFromProps(liProps, "color"); ok {
					liInk = h
				}
				runs := extractInlineRuns(c, sheet, liInk, fontPt, false, false)
				if len(runs) == 0 {
					continue
				}
				paras = append(paras, pptxParagraph{
					runs:         runs,
					align:        align,
					bullet:       !ordered,
					ordered:      ordered,
					spaceAfterPt: 8,
				})
				totalH += estimateTextHeightPx(plainTextRuns(runs), fontPx, curBox.w-44) + 12
			}
			if len(paras) > 0 {
				model.shapes = append(model.shapes, pptxShape{
					kind:       shapeTextBox,
					name:       "List",
					xPx:        curBox.x,
					yPx:        *localTop,
					wPx:        curBox.w,
					hPx:        math.Max(48, totalH),
					paragraphs: paras,
				})
				if !isAbs {
					*localTop += totalH + 20
				}
			}
			return

		case "h1", "h2", "h3", "h4", "p", "blockquote":
			defaultPx := map[string]float64{
				"h1": 64, "h2": 46, "h3": 28, "h4": 24, "p": 24, "blockquote": 24,
			}[n.tag]
			if fp, ok := parsePxValue(props["font-size"], defaultPx); ok && fp >= 11 {
				defaultPx = fp
			}
			isBold := n.tag == "h1" || n.tag == "h2" || n.tag == "h3" || n.tag == "h4" || isBoldWeight(props["font-weight"])
			isItalic := n.tag == "blockquote" || strings.EqualFold(props["font-style"], "italic")
			runs := extractInlineRuns(n, sheet, ink, pxToPt(defaultPx), isBold, isItalic)
			if len(runs) == 0 {
				return
			}
			fillHex, _ := firstHexFromProps(props, "background-color", "background")
			borderHex, _ := firstHexFromProps(props, "border-color", "border")
			h := estimateTextHeightPx(plainTextRuns(runs), defaultPx, curBox.w) + 12
			if fillHex != "" {
				h += 16
			}
			model.shapes = append(model.shapes, pptxShape{
				kind:       shapeTextBox,
				name:       strings.ToUpper(n.tag),
				xPx:        curBox.x,
				yPx:        *localTop,
				wPx:        curBox.w,
				hPx:        h,
				fillHex6:   fillHex,
				borderHex6: borderHex,
				rounded:    fillHex != "" || borderHex != "",
				paragraphs: []pptxParagraph{{
					runs:  runs,
					align: align,
				}},
			})
			if !isAbs {
				gap := 18.0
				if n.tag == "h1" || n.tag == "h2" {
					gap = 24.0
				}
				*localTop += h + gap
			}
			return
		}

		// Container element (`div`, `section`, `header`, `main`, `article`, `footer`, etc.)
		elemChildren := nonEmptyBlockChildren(n)

		// Detect horizontal Flex / Grid multi-column layout!
		if isHorizontalMultiColumn(props, len(elemChildren)) {
			cols := resolveColumnCount(props, len(elemChildren))
			gapPx := 32.0
			if gp, ok := parsePxValue(props["gap"], curBox.w); ok && gp >= 0 {
				gapPx = gp
			}
			colW := (curBox.w - gapPx*float64(cols-1)) / float64(cols)
			if colW >= 160 {
				rowStart := *localTop
				maxBottom := rowStart
				for idx, child := range elemChildren {
					colIdx := idx % cols
					if idx > 0 && colIdx == 0 {
						rowStart = maxBottom + gapPx
					}
					colX := curBox.x + float64(colIdx)*(colW+gapPx)
					childY := rowStart
					renderCardOrBlock(child, layoutBox{x: colX, y: childY, w: colW}, &childY, ink, align, sheet, &model, walkBlock)
					if childY > maxBottom {
						maxBottom = childY
					}
				}
				if !isAbs {
					*localTop = maxBottom + 24
				}
				return
			}
		}

		// Single styled card container (`background` or `border`) or leaf text `<div>`
		fillHex, hasFill := firstHexFromProps(props, "background-color", "background")
		borderHex, hasBorder := firstHexFromProps(props, "border-color", "border")
		if fillHex == model.bgHex6 {
			hasFill = false
			fillHex = ""
		}

		if !hasStructuredBlockDescendant(n) {
			// Leaf text block (e.g. `.eyebrow`, `.kpi-num`, `.kpi-label`, caption `div`)
			fontPx := 22.0
			if fp, ok := parsePxValue(props["font-size"], 22); ok && fp >= 11 {
				fontPx = fp
			}
			bold := isBoldWeight(props["font-weight"])
			runs := extractInlineRuns(n, sheet, ink, pxToPt(fontPx), bold, false)
			if len(runs) == 0 {
				return
			}
			boxW := curBox.w
			if strings.Contains(props["width"], "fit-content") || strings.Contains(props["display"], "inline") {
				estW := estimateSingleLinePx(plainTextRuns(runs), fontPx) + 44
				if estW < boxW {
					boxW = math.Max(140, estW)
				}
			}
			h := estimateTextHeightPx(plainTextRuns(runs), fontPx, boxW) + 10
			if hasFill || hasBorder {
				h += 14
			}
			model.shapes = append(model.shapes, pptxShape{
				kind:       shapeTextBox,
				name:       "Block",
				xPx:        curBox.x,
				yPx:        *localTop,
				wPx:        boxW,
				hPx:        h,
				fillHex6:   fillHex,
				borderHex6: borderHex,
				rounded:    hasFill || hasBorder,
				paragraphs: []pptxParagraph{{runs: runs, align: align}},
			})
			if !isAbs {
				*localTop += h + 14
			}
			return
		}

		// Container with background/border wrapping multiple inner blocks -> emit background card first, then inner children!
		if (hasFill || hasBorder) && n != slideRoot {
			bgIdx := len(model.shapes)
			padX, padY := 32.0, 26.0
			model.shapes = append(model.shapes, pptxShape{
				kind:       shapeTextBox,
				name:       "Card",
				xPx:        curBox.x,
				yPx:        *localTop,
				wPx:        curBox.w,
				hPx:        80,
				fillHex6:   fillHex,
				borderHex6: borderHex,
				rounded:    true,
			})
			innerY := *localTop + padY
			innerBox := layoutBox{x: curBox.x + padX, y: innerY, w: math.Max(120, curBox.w-2*padX)}
			for _, c := range n.children {
				walkBlock(c, innerBox, &innerY, ink, align)
			}
			cardH := math.Max(64, (innerY-*localTop)+padY-10)
			model.shapes[bgIdx].hPx = cardH
			if !isAbs {
				*localTop += cardH + 22
			}
			return
		}

		for _, c := range n.children {
			walkBlock(c, curBox, localTop, ink, align)
		}
	}

	for _, child := range slideRoot.children {
		walkBlock(child, mainBox, &curY, defaultInk, "l")
	}
	return model
}

func renderCardOrBlock(n *htmlNode, box layoutBox, curTop *float64, ink, align string, sheet cssSheet, model *pptxSlideModel, walkBlock func(*htmlNode, layoutBox, *float64, string, string)) {
	props := sheet.computedProps(n)
	fillHex, hasFill := firstHexFromProps(props, "background-color", "background")
	borderHex, hasBorder := firstHexFromProps(props, "border-color", "border")
	if cHex, ok := firstHexFromProps(props, "color"); ok {
		ink = cHex
	}
	if (hasFill || hasBorder) && hasStructuredBlockDescendant(n) {
		bgIdx := len(model.shapes)
		padX, padY := 30.0, 26.0
		model.shapes = append(model.shapes, pptxShape{
			kind:       shapeTextBox,
			name:       "ColumnCard",
			xPx:        box.x,
			yPx:        *curTop,
			wPx:        box.w,
			hPx:        120,
			fillHex6:   fillHex,
			borderHex6: borderHex,
			rounded:    true,
		})
		innerY := *curTop + padY
		innerBox := layoutBox{x: box.x + padX, y: innerY, w: math.Max(100, box.w-2*padX)}
		for _, c := range n.children {
			walkBlock(c, innerBox, &innerY, ink, align)
		}
		cardH := math.Max(90, (innerY-*curTop)+padY-8)
		model.shapes[bgIdx].hPx = cardH
		*curTop += cardH
		return
	}
	walkBlock(n, box, curTop, ink, align)
}

func findFirstTag(n *htmlNode, tag string) *htmlNode {
	if n == nil {
		return nil
	}
	if n.tag == tag {
		return n
	}
	for _, c := range n.children {
		if hit := findFirstTag(c, tag); hit != nil {
			return hit
		}
	}
	return nil
}

func firstHexFromProps(props map[string]string, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, ok := props[k]; ok {
			if h, ok2 := parseCSSHex6(v); ok2 {
				return h, true
			}
		}
	}
	return "", false
}

func isBoldWeight(w string) bool {
	w = strings.ToLower(strings.TrimSpace(w))
	if w == "bold" || w == "bolder" {
		return true
	}
	if n, err := strconv.Atoi(w); err == nil && n >= 600 {
		return true
	}
	return false
}

func nonEmptyBlockChildren(n *htmlNode) []*htmlNode {
	var out []*htmlNode
	for _, c := range n.children {
		if c.tag == "" || c.tag == "style" || c.tag == "script" || c.tag == "aside" {
			continue
		}
		out = append(out, c)
	}
	return out
}

func isHorizontalMultiColumn(props map[string]string, childCount int) bool {
	if childCount < 2 || childCount > 6 {
		return false
	}
	disp := strings.ToLower(strings.TrimSpace(props["display"]))
	if strings.Contains(disp, "grid") {
		cols := strings.TrimSpace(props["grid-template-columns"])
		if cols == "" || cols == "1fr" || cols == "none" {
			return childCount >= 2 && cols != "1fr" && cols != ""
		}
		return true
	}
	if strings.Contains(disp, "flex") {
		dir := strings.ToLower(strings.TrimSpace(props["flex-direction"]))
		return !strings.HasPrefix(dir, "column")
	}
	return false
}

var repeatColsRe = regexp.MustCompile(`repeat\(\s*(\d+)`)

func resolveColumnCount(props map[string]string, childCount int) int {
	if cols := strings.TrimSpace(props["grid-template-columns"]); cols != "" {
		if m := repeatColsRe.FindStringSubmatch(cols); len(m) == 2 {
			if k, err := strconv.Atoi(m[1]); err == nil && k >= 2 && k <= 6 {
				return k
			}
		}
		parts := strings.Fields(cols)
		if len(parts) >= 2 && len(parts) <= 6 {
			return len(parts)
		}
	}
	return min(4, max(2, childCount))
}

func hasStructuredBlockDescendant(n *htmlNode) bool {
	for _, c := range n.children {
		switch c.tag {
		case "div", "section", "article", "header", "footer", "h1", "h2", "h3", "h4", "p", "ul", "ol", "table", "img", "blockquote":
			return true
		}
		if hasStructuredBlockDescendant(c) {
			return true
		}
	}
	return false
}

func extractInlineRuns(n *htmlNode, sheet cssSheet, colorHex string, fontPt float64, bold, italic bool) []pptxTextRun {
	var runs []pptxTextRun
	var walk func(cur *htmlNode, col string, pt float64, b, it, code bool)
	walk = func(cur *htmlNode, col string, pt float64, b, it, code bool) {
		if cur == nil || cur.tag == "style" || cur.tag == "script" || cur.tag == "aside" {
			return
		}
		if cur.tag == "" {
			txt := collapseWSPreserveEdges(cur.text)
			if txt != "" {
				runs = append(runs, pptxTextRun{
					text:      txt,
					bold:      b,
					italic:    it,
					code:      code,
					colorHex6: col,
					fontPt:    pt,
				})
			}
			return
		}
		if cur.tag == "br" {
			runs = append(runs, pptxTextRun{text: "\n", bold: b, italic: it, code: code, colorHex6: col, fontPt: pt})
			return
		}
		props := sheet.computedProps(cur)
		if h, ok := firstHexFromProps(props, "color"); ok {
			col = h
		}
		if fp, ok := parsePxValue(props["font-size"], pt*(4.0/3.0)); ok && fp >= 10 {
			pt = pxToPt(fp)
		}
		if cur.tag == "strong" || cur.tag == "b" || isBoldWeight(props["font-weight"]) {
			b = true
		}
		if cur.tag == "em" || cur.tag == "i" || strings.EqualFold(props["font-style"], "italic") {
			it = true
		}
		if cur.tag == "code" {
			code = true
		}
		for _, c := range cur.children {
			walk(c, col, pt, b, it, code)
		}
	}
	walk(n, colorHex, fontPt, bold, italic, false)

	// Trim leading/trailing whitespace across the paragraph runs
	if len(runs) == 0 {
		return nil
	}
	runs[0].text = strings.TrimLeft(runs[0].text, " \t\r\n")
	runs[len(runs)-1].text = strings.TrimRight(runs[len(runs)-1].text, " \t\r\n")
	var cleaned []pptxTextRun
	for _, r := range runs {
		if r.text != "" {
			cleaned = append(cleaned, r)
		}
	}
	return cleaned
}

func extractHTMLTableRows(tbl *htmlNode, sheet cssSheet, defaultInk, accentHex string) [][][]pptxTextRun {
	var trNodes []*htmlNode
	var findTRs func(cur *htmlNode)
	findTRs = func(cur *htmlNode) {
		if cur.tag == "tr" {
			trNodes = append(trNodes, cur)
			return
		}
		for _, c := range cur.children {
			if c.tag != "table" {
				findTRs(c)
			}
		}
	}
	findTRs(tbl)
	if len(trNodes) == 0 {
		return nil
	}

	maxCols := 0
	var rawRows [][][]pptxTextRun
	for rIdx, tr := range trNodes {
		var rowCells [][]pptxTextRun
		for _, cell := range tr.children {
			if cell.tag != "th" && cell.tag != "td" {
				continue
			}
			cProps := sheet.computedProps(cell)
			cInk := defaultInk
			if h, ok := firstHexFromProps(cProps, "color"); ok {
				cInk = h
			} else if cell.tag == "th" && rIdx == 0 {
				cInk = accentHex
			}
			isHdr := cell.tag == "th" || rIdx == 0
			runs := extractInlineRuns(cell, sheet, cInk, 14.5, isHdr, false)
			rowCells = append(rowCells, runs)
		}
		if len(rowCells) > maxCols {
			maxCols = len(rowCells)
		}
		if len(rowCells) > 0 {
			rawRows = append(rawRows, rowCells)
		}
	}
	if maxCols == 0 {
		return nil
	}
	for i := range rawRows {
		for len(rawRows[i]) < maxCols {
			rawRows[i] = append(rawRows[i], nil)
		}
	}
	return rawRows
}

func loadSlideImageBytes(absRoot, src string) (raw []byte, ext string, key string, ok bool) {
	if src == "" {
		return nil, "", "", false
	}
	// 1. Data URI `data:image/png;base64,...`
	if strings.HasPrefix(src, "data:image/") {
		semi := strings.Index(src, ";base64,")
		if semi > len("data:image/") {
			subMime := strings.ToLower(src[len("data:image/"):semi])
			dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(src[semi+8:]))
			if err == nil && len(dec) > 0 {
				if e, supported := normalizePPTXImageExt(subMime, dec); supported {
					return dec, e, "data:" + src[semi+8:min(len(src), semi+48)], true
				}
			}
		}
		return nil, "", "", false
	}

	// 2. `/_blob/<id>` or `_blob/<id>`
	clean := strings.Split(strings.Split(src, "?")[0], "#")[0]
	if strings.HasPrefix(clean, "/_blob/") || strings.HasPrefix(clean, "_blob/") {
		id := strings.TrimPrefix(strings.TrimPrefix(clean, "/_blob/"), "_blob/")
		if dot := strings.IndexByte(id, '.'); dot > 0 {
			id = id[:dot]
		}
		if id == "" || strings.ContainsAny(id, "/\\.") {
			return nil, "", "", false
		}
		for _, dirRel := range []string{"_blobs", filepath.Join("project", "_blobs"), filepath.Join("project", "assets")} {
			dir := filepath.Join(absRoot, dirRel)
			ents, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, ent := range ents {
				if ent.IsDir() || strings.HasSuffix(ent.Name(), ".json") {
					continue
				}
				if ent.Name() == id || strings.HasPrefix(ent.Name(), id+".") {
					full := filepath.Join(dir, ent.Name())
					if data, rerr := os.ReadFile(full); rerr == nil && len(data) > 0 {
						if e, supported := normalizePPTXImageExt(filepath.Ext(ent.Name()), data); supported {
							return data, e, "blob:" + id, true
						}
					}
				}
			}
		}
		return nil, "", "", false
	}

	// 3. Relative project path (`project/assets/foo.png`, `./assets/foo.png`, `assets/foo.png`)
	if strings.Contains(clean, "://") {
		return nil, "", "", false
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(filepath.ToSlash(clean), "./"), "/")
	if !strings.HasPrefix(rel, "project/") {
		rel = "project/" + rel
	}
	if hasTraversalSegment(rel) {
		return nil, "", "", false
	}
	full := filepath.Join(absRoot, filepath.FromSlash(rel))
	relCheck, err := filepath.Rel(absRoot, full)
	if err != nil || strings.HasPrefix(relCheck, "..") {
		return nil, "", "", false
	}
	if data, rerr := os.ReadFile(full); rerr == nil && len(data) > 0 {
		if e, supported := normalizePPTXImageExt(filepath.Ext(full), data); supported {
			return data, e, "file:" + rel, true
		}
	}
	return nil, "", "", false
}

func normalizePPTXImageExt(hint string, data []byte) (string, bool) {
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return "png", true
	}
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "jpeg", true
	}
	if len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))) {
		return "gif", true
	}
	h := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(hint)), ".")
	switch h {
	case "png":
		return "png", true
	case "jpg", "jpeg":
		return "jpeg", true
	case "gif":
		return "gif", true
	}
	return "", false
}

func pxToEMU(px float64) int64 {
	return int64(math.Round(px * pptxEMUPerPx))
}

func pxToPt(px float64) float64 {
	// On a 1920px -> 13.333in (960pt) widescreen canvas, 1px = 0.5pt!
	// Scaling HTML 1920px coordinates by 0.52 produces crisp PowerPoint native typography (e.g. 80px -> 42pt, 56px -> 29pt, 24px -> 13pt).
	return math.Max(10, math.Min(64, math.Round(px*0.52*10)/10))
}

func estimateSingleLinePx(text string, fontPx float64) float64 {
	w := 0.0
	for _, r := range text {
		if r > 0x7F {
			w += fontPx * 1.02
		} else {
			w += fontPx * 0.58
		}
	}
	return w
}

func estimateTextHeightPx(text string, fontPx, availW float64) float64 {
	if availW <= 40 {
		availW = 200
	}
	lines := 0
	for _, seg := range strings.Split(text, "\n") {
		lw := estimateSingleLinePx(seg, fontPx)
		wrapped := int(math.Ceil(lw / math.Max(60, availW-16)))
		if wrapped < 1 {
			wrapped = 1
		}
		lines += wrapped
	}
	if lines < 1 {
		lines = 1
	}
	return float64(lines)*fontPx*1.38 + 8
}

func plainTextRuns(runs []pptxTextRun) string {
	var b strings.Builder
	for _, r := range runs {
		b.WriteString(r.text)
	}
	return b.String()
}

func collapseWS(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func collapseWSPreserveEdges(s string) string {
	if s == "" {
		return ""
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return " "
	}
	joined := strings.Join(fields, " ")
	leading := s[0] == ' ' || s[0] == '\t' || s[0] == '\n' || s[0] == '\r'
	trailing := s[len(s)-1] == ' ' || s[len(s)-1] == '\t' || s[len(s)-1] == '\n' || s[len(s)-1] == '\r'
	if leading {
		joined = " " + joined
	}
	if trailing {
		joined = joined + " "
	}
	return joined
}

// ---------- OOXML `.pptx` ZIP Package Assembly ----------

func xmlEsc(s string) string {
	var buf bytes.Buffer
	for _, r := range s {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
			continue
		}
		buf.WriteRune(r)
	}
	var out bytes.Buffer
	_ = xml.EscapeText(&out, buf.Bytes())
	return out.String()
}

func buildPPTXZip(title string, slides []pptxSlideModel, media []pptxMediaAsset) ([]byte, error) {
	nowISO := time.Now().UTC().Format(time.RFC3339)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)

	writeEntry := func(name string, content []byte) error {
		hdr := &zip.FileHeader{
			Name:   name,
			Method: zip.Deflate,
		}
		hdr.Modified = time.Now().UTC()
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = w.Write(content)
		return err
	}

	if err := writeEntry("[Content_Types].xml", []byte(buildPPTXContentTypesXML(len(slides)))); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("_rels/.rels", []byte(pptxRootRelsXML)); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("docProps/core.xml", []byte(buildPPTXCorePropsXML(title, nowISO))); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("docProps/app.xml", []byte(buildPPTXAppPropsXML(len(slides)))); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("ppt/presentation.xml", []byte(buildPPTXPresentationXML(len(slides)))); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("ppt/_rels/presentation.xml.rels", []byte(buildPPTXPresentationRelsXML(len(slides)))); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("ppt/presProps.xml", []byte(pptxPresPropsXML)); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("ppt/viewProps.xml", []byte(pptxViewPropsXML)); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("ppt/tableStyles.xml", []byte(pptxTableStylesXML)); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("ppt/theme/theme1.xml", []byte(pptxTheme1XML)); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("ppt/slideMasters/slideMaster1.xml", []byte(pptxSlideMaster1XML)); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("ppt/slideMasters/_rels/slideMaster1.xml.rels", []byte(pptxSlideMaster1RelsXML)); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("ppt/slideLayouts/slideLayout1.xml", []byte(pptxSlideLayout1XML)); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := writeEntry("ppt/slideLayouts/_rels/slideLayout1.xml.rels", []byte(pptxSlideLayout1RelsXML)); err != nil {
		_ = zw.Close()
		return nil, err
	}

	mediaByIndex := make(map[int]pptxMediaAsset, len(media))
	for _, m := range media {
		mediaByIndex[m.index] = m
		if err := writeEntry("ppt/media/"+m.fileName, m.data); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}

	for idx, sl := range slides {
		sNum := idx + 1
		slideXML, slideRelsXML := buildPPTXSlideAndRelsXML(sl, mediaByIndex)
		if err := writeEntry(fmt.Sprintf("ppt/slides/slide%d.xml", sNum), []byte(slideXML)); err != nil {
			_ = zw.Close()
			return nil, err
		}
		if err := writeEntry(fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", sNum), []byte(slideRelsXML)); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}
	return zipBuf.Bytes(), nil
}

func buildPPTXContentTypesXML(slideCount int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` + "\n")
	b.WriteString(`  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` + "\n")
	b.WriteString(`  <Default Extension="xml" ContentType="application/xml"/>` + "\n")
	b.WriteString(`  <Default Extension="png" ContentType="image/png"/>` + "\n")
	b.WriteString(`  <Default Extension="jpeg" ContentType="image/jpeg"/>` + "\n")
	b.WriteString(`  <Default Extension="jpg" ContentType="image/jpeg"/>` + "\n")
	b.WriteString(`  <Default Extension="gif" ContentType="image/gif"/>` + "\n")
	b.WriteString(`  <Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>` + "\n")
	b.WriteString(`  <Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/>` + "\n")
	b.WriteString(`  <Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/>` + "\n")
	b.WriteString(`  <Override PartName="/ppt/presProps.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presProps+xml"/>` + "\n")
	b.WriteString(`  <Override PartName="/ppt/viewProps.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.viewProps+xml"/>` + "\n")
	b.WriteString(`  <Override PartName="/ppt/tableStyles.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.tableStyles+xml"/>` + "\n")
	b.WriteString(`  <Override PartName="/ppt/theme/theme1.xml" ContentType="application/vnd.openxmlformats-officedocument.theme+xml"/>` + "\n")
	b.WriteString(`  <Override PartName="/ppt/slideMasters/slideMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideMaster+xml"/>` + "\n")
	b.WriteString(`  <Override PartName="/ppt/slideLayouts/slideLayout1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideLayout+xml"/>` + "\n")
	for i := 1; i <= slideCount; i++ {
		fmt.Fprintf(&b, `  <Override PartName="/ppt/slides/slide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>`+"\n", i)
	}
	b.WriteString(`</Types>`)
	return b.String()
}

const pptxRootRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="ppt/presentation.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>
  <Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/extended-properties" Target="docProps/app.xml"/>
</Relationships>`

func buildPPTXCorePropsXML(title, nowISO string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <dc:title>` + xmlEsc(title) + `</dc:title>
  <dc:creator>Agent Lite Studio Slides</dc:creator>
  <cp:lastModifiedBy>Agent Lite Studio Slides</cp:lastModifiedBy>
  <dcterms:created xsi:type="dcterms:W3CDTF">` + xmlEsc(nowISO) + `</dcterms:created>
  <dcterms:modified xsi:type="dcterms:W3CDTF">` + xmlEsc(nowISO) + `</dcterms:modified>
</cp:coreProperties>`
}

func buildPPTXAppPropsXML(slideCount int) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties" xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes">
  <TotalTime>0</TotalTime>
  <Words>0</Words>
  <Application>Agent Lite Studio Slides</Application>
  <PresentationFormat>Widescreen</PresentationFormat>
  <Paragraphs>0</Paragraphs>
  <Slides>%d</Slides>
  <Notes>0</Notes>
  <HiddenSlides>0</HiddenSlides>
  <MMClips>0</MMClips>
  <ScaleCrop>false</ScaleCrop>
  <Company></Company>
  <LinksUpToDate>false</LinksUpToDate>
  <SharedDoc>false</SharedDoc>
  <HyperlinksChanged>false</HyperlinksChanged>
  <AppVersion>16.0000</AppVersion>
</Properties>`, slideCount)
}

func buildPPTXPresentationXML(slideCount int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<p:presentation xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" saveSubsetFonts="1">` + "\n")
	b.WriteString(`  <p:sldMasterIdLst>` + "\n")
	b.WriteString(`    <p:sldMasterId id="2147483648" r:id="rId1"/>` + "\n")
	b.WriteString(`  </p:sldMasterIdLst>` + "\n")
	b.WriteString(`  <p:sldIdLst>` + "\n")
	for i := 1; i <= slideCount; i++ {
		fmt.Fprintf(&b, `    <p:sldId id="%d" r:id="rIdSlide%d"/>`+"\n", 255+i, i)
	}
	b.WriteString(`  </p:sldIdLst>` + "\n")
	fmt.Fprintf(&b, `  <p:sldSz cx="%d" cy="%d"/>`+"\n", pptxSlideWidthEMU, pptxSlideHeightEMU)
	b.WriteString(`  <p:notesSz cx="6858000" cy="9144000"/>` + "\n")
	b.WriteString(`  <p:defaultTextStyle>` + "\n")
	b.WriteString(`    <a:defPPr><a:defRPr lang="zh-CN" altLang="en-US"/></a:defPPr>` + "\n")
	b.WriteString(`    <a:lvl1pPr marL="0" algn="l" defTabSz="914400" rtl="0" eaLnBrk="1" latinLnBrk="0" hangingPunct="1">` + "\n")
	b.WriteString(`      <a:defRPr sz="1800" kern="1200"><a:solidFill><a:schemeClr val="tx1"/></a:solidFill><a:latin typeface="PingFang SC"/><a:ea typeface="PingFang SC"/><a:cs typeface="Microsoft YaHei"/></a:defRPr>` + "\n")
	b.WriteString(`    </a:lvl1pPr>` + "\n")
	b.WriteString(`  </p:defaultTextStyle>` + "\n")
	b.WriteString(`</p:presentation>`)
	return b.String()
}

func buildPPTXPresentationRelsXML(slideCount int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + "\n")
	b.WriteString(`  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideMaster" Target="slideMasters/slideMaster1.xml"/>` + "\n")
	b.WriteString(`  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/presProps" Target="presProps.xml"/>` + "\n")
	b.WriteString(`  <Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/viewProps" Target="viewProps.xml"/>` + "\n")
	b.WriteString(`  <Relationship Id="rId4" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/theme" Target="theme/theme1.xml"/>` + "\n")
	b.WriteString(`  <Relationship Id="rId5" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/tableStyles" Target="tableStyles.xml"/>` + "\n")
	for i := 1; i <= slideCount; i++ {
		fmt.Fprintf(&b, `  <Relationship Id="rIdSlide%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide%d.xml"/>`+"\n", i, i)
	}
	b.WriteString(`</Relationships>`)
	return b.String()
}

const pptxPresPropsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:presentationPr xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"/>`

const pptxViewPropsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:viewPr xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" lastView="sldView">
  <p:normalViewPr>
    <p:restoredLeft sz="15620"/>
    <p:restoredTop sz="94660"/>
  </p:normalViewPr>
  <p:slideViewPr>
    <p:cSldViewPr>
      <p:cViewPr varScale="1">
        <p:scale><a:sx n="100" d="100"/><a:sy n="100" d="100"/></p:scale>
        <p:origin x="0" y="0"/>
      </p:cViewPr>
    </p:cSldViewPr>
  </p:slideViewPr>
</p:viewPr>`

const pptxTableStylesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<a:tblStyleLst xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" def="{5C22544A-7EE6-4342-B048-85BDC9FD1C3A}"/>`

const pptxTheme1XML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" name="AgentLiteQuietM3E">
  <a:themeElements>
    <a:clrScheme name="QuietM3E">
      <a:dk1><a:srgbClr val="17191F"/></a:dk1>
      <a:lt1><a:srgbClr val="FFFFFF"/></a:lt1>
      <a:dk2><a:srgbClr val="2C313D"/></a:dk2>
      <a:lt2><a:srgbClr val="F4F6FB"/></a:lt2>
      <a:accent1><a:srgbClr val="2952B3"/></a:accent1>
      <a:accent2><a:srgbClr val="136C38"/></a:accent2>
      <a:accent3><a:srgbClr val="8A4F08"/></a:accent3>
      <a:accent4><a:srgbClr val="A8251E"/></a:accent4>
      <a:accent5><a:srgbClr val="4A5568"/></a:accent5>
      <a:accent6><a:srgbClr val="335CBD"/></a:accent6>
      <a:hlink><a:srgbClr val="2952B3"/></a:hlink>
      <a:folHlink><a:srgbClr val="525866"/></a:folHlink>
    </a:clrScheme>
    <a:fontScheme name="QuietM3EFonts">
      <a:majorFont>
        <a:latin typeface="PingFang SC"/>
        <a:ea typeface="PingFang SC"/>
        <a:cs typeface="Microsoft YaHei"/>
      </a:majorFont>
      <a:minorFont>
        <a:latin typeface="PingFang SC"/>
        <a:ea typeface="PingFang SC"/>
        <a:cs typeface="Microsoft YaHei"/>
      </a:minorFont>
    </a:fontScheme>
    <a:fmtScheme name="QuietM3EFormat">
      <a:fillStyleLst>
        <a:solidFill><a:schemeClr val="phClr"/></a:solidFill>
        <a:solidFill><a:schemeClr val="phClr"/></a:solidFill>
        <a:solidFill><a:schemeClr val="phClr"/></a:solidFill>
      </a:fillStyleLst>
      <a:lnStyleLst>
        <a:ln w="9525" cap="flat" cmpd="sng" algn="ctr"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln>
        <a:ln w="19050" cap="flat" cmpd="sng" algn="ctr"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln>
        <a:ln w="25400" cap="flat" cmpd="sng" algn="ctr"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln>
      </a:lnStyleLst>
      <a:effectStyleLst>
        <a:effectStyle><a:effectLst/></a:effectStyle>
        <a:effectStyle><a:effectLst/></a:effectStyle>
        <a:effectStyle><a:effectLst/></a:effectStyle>
      </a:effectStyleLst>
      <a:bgFillStyleLst>
        <a:solidFill><a:schemeClr val="phClr"/></a:solidFill>
        <a:solidFill><a:schemeClr val="phClr"/></a:solidFill>
        <a:solidFill><a:schemeClr val="phClr"/></a:solidFill>
      </a:bgFillStyleLst>
    </a:fmtScheme>
  </a:themeElements>
  <a:objectDefaults/>
  <a:extraClrSchemeLst/>
</a:theme>`

const pptxSlideMaster1XML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:sldMaster xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">
  <p:cSld>
    <p:bg>
      <p:bgRef idx="1001"><a:schemeClr val="bg1"/></p:bgRef>
    </p:bg>
    <p:spTree>
      <p:nvGrpSpPr>
        <p:cNvPr id="1" name=""/>
        <p:cNvGrpSpPr/>
        <p:nvPr/>
      </p:nvGrpSpPr>
      <p:grpSpPr>
        <a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm>
      </p:grpSpPr>
    </p:spTree>
  </p:cSld>
  <p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/>
  <p:sldLayoutIdLst>
    <p:sldLayoutId id="2147483649" r:id="rId1"/>
  </p:sldLayoutIdLst>
  <p:txStyles>
    <p:titleStyle>
      <a:lvl1pPr algn="l"><a:defRPr sz="3600" b="1"><a:solidFill><a:schemeClr val="tx1"/></a:solidFill><a:latin typeface="PingFang SC"/><a:ea typeface="PingFang SC"/></a:defRPr></a:lvl1pPr>
    </p:titleStyle>
    <p:bodyStyle>
      <a:lvl1pPr marL="285750" indent="-285750" algn="l"><a:defRPr sz="1800"><a:solidFill><a:schemeClr val="tx1"/></a:solidFill><a:latin typeface="PingFang SC"/><a:ea typeface="PingFang SC"/></a:defRPr></a:lvl1pPr>
    </p:bodyStyle>
    <p:otherStyle>
      <a:lvl1pPr algn="l"><a:defRPr sz="1600"><a:solidFill><a:schemeClr val="tx1"/></a:solidFill><a:latin typeface="PingFang SC"/><a:ea typeface="PingFang SC"/></a:defRPr></a:lvl1pPr>
    </p:otherStyle>
  </p:txStyles>
</p:sldMaster>`

const pptxSlideMaster1RelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/theme" Target="../theme/theme1.xml"/>
</Relationships>`

const pptxSlideLayout1XML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:sldLayout xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" type="blank" preserve="1">
  <p:cSld name="Blank Widescreen">
    <p:spTree>
      <p:nvGrpSpPr>
        <p:cNvPr id="1" name=""/>
        <p:cNvGrpSpPr/>
        <p:nvPr/>
      </p:nvGrpSpPr>
      <p:grpSpPr>
        <a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm>
      </p:grpSpPr>
    </p:spTree>
  </p:cSld>
  <p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr>
</p:sldLayout>`

const pptxSlideLayout1RelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideMaster" Target="../slideMasters/slideMaster1.xml"/>
</Relationships>`

func buildPPTXSlideAndRelsXML(sl pptxSlideModel, mediaByIdx map[int]pptxMediaAsset) (string, string) {
	type imgRel struct {
		rID      string
		fileName string
	}
	var imgRels []imgRel
	relByMedia := map[int]string{}
	allocImgRel := func(mIdx int) string {
		if rID, ok := relByMedia[mIdx]; ok {
			return rID
		}
		asset := mediaByIdx[mIdx]
		rID := fmt.Sprintf("rIdImg%d", len(imgRels)+1)
		relByMedia[mIdx] = rID
		imgRels = append(imgRels, imgRel{rID: rID, fileName: asset.fileName})
		return rID
	}

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">` + "\n")
	b.WriteString(`  <p:cSld>` + "\n")
	if sl.bgHex6 != "" {
		fmt.Fprintf(&b, `    <p:bg><p:bgPr><a:solidFill><a:srgbClr val="%s"/></a:solidFill><a:effectLst/></p:bgPr></p:bg>`+"\n", xmlEsc(sl.bgHex6))
	}
	b.WriteString(`    <p:spTree>` + "\n")
	b.WriteString(`      <p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr>` + "\n")
	b.WriteString(`      <p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr>` + "\n")

	nextID := 2
	for _, sh := range sl.shapes {
		objID := nextID
		nextID++
		x := max(int64(0), pxToEMU(sh.xPx))
		y := max(int64(0), pxToEMU(sh.yPx))
		cx := max(int64(91440), pxToEMU(sh.wPx))
		cy := max(int64(91440), pxToEMU(sh.hPx))
		if y >= pptxSlideHeightEMU-91440 {
			continue
		}

		switch sh.kind {
		case shapeTextBox:
			geom := "rect"
			avLst := "<a:avLst/>"
			if sh.rounded {
				geom = "roundRect"
				avLst = `<a:avLst><a:gd name="adj" fmla="val 8000"/></a:avLst>`
			}
			b.WriteString(`      <p:sp>` + "\n")
			fmt.Fprintf(&b, `        <p:nvSpPr><p:cNvPr id="%d" name="%s %d"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr>`+"\n", objID, xmlEsc(sh.name), objID)
			b.WriteString(`        <p:spPr>` + "\n")
			fmt.Fprintf(&b, `          <a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm>`+"\n", x, y, cx, cy)
			fmt.Fprintf(&b, `          <a:prstGeom prst="%s">%s</a:prstGeom>`+"\n", geom, avLst)
			if sh.fillHex6 != "" {
				fmt.Fprintf(&b, `          <a:solidFill><a:srgbClr val="%s"/></a:solidFill>`+"\n", xmlEsc(sh.fillHex6))
			} else {
				b.WriteString(`          <a:noFill/>` + "\n")
			}
			if sh.borderHex6 != "" {
				fmt.Fprintf(&b, `          <a:ln w="12700"><a:solidFill><a:srgbClr val="%s"/></a:solidFill></a:ln>`+"\n", xmlEsc(sh.borderHex6))
			} else {
				b.WriteString(`          <a:ln><a:noFill/></a:ln>` + "\n")
			}
			b.WriteString(`        </p:spPr>` + "\n")
			b.WriteString(`        <p:txBody>` + "\n")
			if sh.fillHex6 != "" || sh.borderHex6 != "" {
				b.WriteString(`          <a:bodyPr wrap="square" lIns="137160" tIns="91440" rIns="137160" bIns="91440" anchor="ctr"><a:spAutoFit/></a:bodyPr>` + "\n")
			} else {
				b.WriteString(`          <a:bodyPr wrap="square" lIns="0" tIns="0" rIns="0" bIns="0" anchor="t"><a:spAutoFit/></a:bodyPr>` + "\n")
			}
			b.WriteString(`          <a:lstStyle/>` + "\n")
			if len(sh.paragraphs) == 0 {
				b.WriteString(`          <a:p><a:endParaRPr lang="zh-CN"/></a:p>` + "\n")
			} else {
				for _, para := range sh.paragraphs {
					writePPTXParagraphXML(&b, para, sl.defaultInk)
				}
			}
			b.WriteString(`        </p:txBody>` + "\n")
			b.WriteString(`      </p:sp>` + "\n")

		case shapePicture:
			if _, ok := mediaByIdx[sh.mediaIdx]; !ok {
				continue
			}
			rID := allocImgRel(sh.mediaIdx)
			b.WriteString(`      <p:pic>` + "\n")
			fmt.Fprintf(&b, `        <p:nvPicPr><p:cNvPr id="%d" name="Picture %d"/><p:cNvPicPr><a:picLocks noChangeAspect="1"/></p:cNvPicPr><p:nvPr/></p:nvPicPr>`+"\n", objID, objID)
			fmt.Fprintf(&b, `        <p:blipFill><a:blip r:embed="%s"/><a:stretch><a:fillRect/></a:stretch></p:blipFill>`+"\n", xmlEsc(rID))
			b.WriteString(`        <p:spPr>` + "\n")
			fmt.Fprintf(&b, `          <a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm>`+"\n", x, y, cx, cy)
			b.WriteString(`          <a:prstGeom prst="rect"><a:avLst/></a:prstGeom>` + "\n")
			b.WriteString(`        </p:spPr>` + "\n")
			b.WriteString(`      </p:pic>` + "\n")

		case shapeTable:
			if len(sh.tableRows) == 0 || len(sh.tableRows[0]) == 0 {
				continue
			}
			colCount := len(sh.tableRows[0])
			colW := cx / int64(colCount)
			rowH := max(int64(320000), cy/int64(len(sh.tableRows)))
			b.WriteString(`      <p:graphicFrame>` + "\n")
			fmt.Fprintf(&b, `        <p:nvGraphicFramePr><p:cNvPr id="%d" name="Table %d"/><p:cNvGraphicFramePr><a:graphicFrameLocks noGrp="1"/></p:cNvGraphicFramePr><p:nvPr/></p:nvGraphicFramePr>`+"\n", objID, objID)
			fmt.Fprintf(&b, `        <p:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></p:xfrm>`+"\n", x, y, cx, cy)
			b.WriteString(`        <a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/table">` + "\n")
			b.WriteString(`          <a:tbl>` + "\n")
			b.WriteString(`            <a:tblPr firstRow="1" bandRow="1"/>` + "\n")
			b.WriteString(`            <a:tblGrid>`)
			for c := 0; c < colCount; c++ {
				fmt.Fprintf(&b, `<a:gridCol w="%d"/>`, colW)
			}
			b.WriteString(`</a:tblGrid>` + "\n")
			hdrFill := "E9EFFC"
			bdrHex := "D0D7E6"
			if isDarkHex6(sl.bgHex6) {
				hdrFill = "283044"
				bdrHex = "3D465E"
			}
			for rIdx, row := range sh.tableRows {
				fmt.Fprintf(&b, `            <a:tr h="%d">`+"\n", rowH)
				for c := 0; c < colCount; c++ {
					b.WriteString(`              <a:tc>` + "\n")
					b.WriteString(`                <a:txBody><a:bodyPr/><a:lstStyle/>` + "\n")
					var cellRuns []pptxTextRun
					if c < len(row) {
						cellRuns = row[c]
					}
					if len(cellRuns) == 0 {
						b.WriteString(`                  <a:p><a:endParaRPr lang="zh-CN" sz="1400"/></a:p>` + "\n")
					} else {
						writePPTXParagraphXML(&b, pptxParagraph{runs: cellRuns, align: "l"}, sh.tableInk)
					}
					b.WriteString(`                </a:txBody>` + "\n")
					cellFill := sh.tableBgHex
					if rIdx == 0 {
						cellFill = hdrFill
					}
					fmt.Fprintf(&b, `                <a:tcPr marL="114300" marR="114300" marT="68580" marB="68580" anchor="ctr">`+
						`<a:lnL w="12700"><a:solidFill><a:srgbClr val="%s"/></a:solidFill></a:lnL>`+
						`<a:lnR w="12700"><a:solidFill><a:srgbClr val="%s"/></a:solidFill></a:lnR>`+
						`<a:lnT w="12700"><a:solidFill><a:srgbClr val="%s"/></a:solidFill></a:lnT>`+
						`<a:lnB w="12700"><a:solidFill><a:srgbClr val="%s"/></a:solidFill></a:lnB>`+
						`<a:solidFill><a:srgbClr val="%s"/></a:solidFill></a:tcPr>`+"\n",
						bdrHex, bdrHex, bdrHex, bdrHex, cellFill)
					b.WriteString(`              </a:tc>` + "\n")
				}
				b.WriteString(`            </a:tr>` + "\n")
			}
			b.WriteString(`          </a:tbl>` + "\n")
			b.WriteString(`        </a:graphicData></a:graphic>` + "\n")
			b.WriteString(`      </p:graphicFrame>` + "\n")
		}
	}

	b.WriteString(`    </p:spTree>` + "\n")
	b.WriteString(`  </p:cSld>` + "\n")
	b.WriteString(`  <p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr>` + "\n")
	b.WriteString(`</p:sld>`)

	var rb strings.Builder
	rb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	rb.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + "\n")
	rb.WriteString(`  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/>` + "\n")
	for _, ir := range imgRels {
		fmt.Fprintf(&rb, `  <Relationship Id="%s" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="../media/%s"/>`+"\n", xmlEsc(ir.rID), xmlEsc(ir.fileName))
	}
	rb.WriteString(`</Relationships>`)

	return b.String(), rb.String()
}

func writePPTXParagraphXML(b *strings.Builder, para pptxParagraph, fallbackInk string) {
	algn := para.align
	if algn != "ctr" && algn != "r" {
		algn = "l"
	}
	b.WriteString(`          <a:p>`)
	if para.bullet || para.ordered {
		b.WriteString(fmt.Sprintf(`<a:pPr marL="285750" indent="-285750" algn="%s">`, algn))
		if para.spaceAfterPt > 0 {
			fmt.Fprintf(b, `<a:spcAft><a:spcPts val="%d"/></a:spcAft>`, int(para.spaceAfterPt*100))
		}
		if para.ordered {
			b.WriteString(`<a:buAutoNum type="arabicPeriod"/>`)
		} else {
			b.WriteString(`<a:buChar char="•"/>`)
		}
		b.WriteString(`</a:pPr>`)
	} else {
		fmt.Fprintf(b, `<a:pPr algn="%s"><a:lnSpc><a:spcPct val="125000"/></a:lnSpc></a:pPr>`, algn)
	}

	for _, run := range para.runs {
		sz := int(math.Round(run.fontPt * 100))
		if sz < 900 {
			sz = 1400
		}
		col := run.colorHex6
		if len(col) != 6 {
			col = fallbackInk
		}
		boldAttr := ""
		if run.bold {
			boldAttr = ` b="1"`
		}
		italAttr := ""
		if run.italic {
			italAttr = ` i="1"`
		}
		fontFace := "PingFang SC"
		if run.code {
			fontFace = "Consolas"
		}
		parts := strings.Split(run.text, "\n")
		for idx, seg := range parts {
			if idx > 0 {
				b.WriteString(`<a:br/>`)
			}
			if seg == "" {
				continue
			}
			fmt.Fprintf(b, `<a:r><a:rPr lang="zh-CN" altLang="en-US" sz="%d"%s%s dirty="0"><a:solidFill><a:srgbClr val="%s"/></a:solidFill><a:latin typeface="%s"/><a:ea typeface="PingFang SC"/><a:cs typeface="Microsoft YaHei"/></a:rPr><a:t>%s</a:t></a:r>`,
				sz, boldAttr, italAttr, xmlEsc(col), xmlEsc(fontFace), xmlEsc(seg))
		}
	}
	b.WriteString(`<a:endParaRPr lang="zh-CN" dirty="0"/></a:p>` + "\n")
}
