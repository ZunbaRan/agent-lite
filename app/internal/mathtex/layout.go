package mathtex

import (
	"math"
	"strings"
	"unicode"

	"github.com/egoist/mygo/style"
)

// Style configures mathematical typesetting metrics and font selection.
type Style struct {
	FontSize    float32
	Color       style.Color
	MonoFont    string
	Display     bool
	MeasureText func(s string, fontSize float32, italic, bold bool) (w, ascent, descent float32)
}

type drawOpKind uint8

const (
	opText drawOpKind = iota
	opLine
	opPolyline
	opDelim
	opCircle
	opTilde
	opHBrace
)

type drawOp struct {
	kind drawOpKind

	// Text glyph run relative to box (x, baselineY).
	text     string
	dx, dy   float32
	width    float32
	fontSize float32
	italic   bool
	bold     bool
	mono     bool
	monoFont string

	// Line / stroke primitives relative to box (x, baselineY).
	x0, y0, x1, y1 float32
	strokeW        float32
	pts            [][2]float32

	// Stretchy delimiter primitive.
	delim      string
	topY, botY float32
	isMiddle   bool

	// Circle / tilde accent parameters.
	r   float32
	amp float32

	// Horizontal brace: top edge at dy, spanning width, amp tall. The beak
	// points up when over is set, and down otherwise.
	over bool
}

// Box is a positioned mathematical bounding box measured in DIPs.
// Height extends above the mathematical baseline and Depth extends below it.
type Box struct {
	Width  float32
	Height float32
	Depth  float32

	ops        []drawOp
	class      AtomClass
	bigOp      bool
	integral   bool
	limitsDisp bool
}

// TotalHeight returns Height + Depth in DIPs.
func (b *Box) TotalHeight() float32 {
	if b == nil {
		return 0
	}
	return b.Height + b.Depth
}

func (b *Box) appendBox(child *Box, dx, dy float32) {
	if child == nil {
		return
	}
	for _, op := range child.ops {
		shifted := op
		switch op.kind {
		case opText:
			shifted.dx += dx
			shifted.dy += dy
		case opLine:
			shifted.x0 += dx
			shifted.y0 += dy
			shifted.x1 += dx
			shifted.y1 += dy
		case opPolyline:
			pts := make([][2]float32, len(op.pts))
			for i, pt := range op.pts {
				pts[i] = [2]float32{pt[0] + dx, pt[1] + dy}
			}
			shifted.pts = pts
		case opDelim:
			shifted.dx += dx
			shifted.topY += dy
			shifted.botY += dy
		case opCircle:
			shifted.x0 += dx
			shifted.y0 += dy
		case opTilde, opHBrace:
			shifted.dx += dx
			shifted.dy += dy
		}
		b.ops = append(b.ops, shifted)
	}
}

type layoutCtx struct {
	st          Style
	fontSize    float32
	display     bool
	scriptLevel int
	fontOverride FontVariant
}

func (c layoutCtx) axisHeight() float32 {
	return 0.28 * c.fontSize
}

func (c layoutCtx) strokeWidth() float32 {
	return max32(1.0, c.fontSize*0.068)
}

func (c layoutCtx) scriptCtx() layoutCtx {
	next := c
	next.display = false
	next.scriptLevel++
	scale := float32(0.71)
	if next.scriptLevel > 1 {
		scale = 0.78
	}
	minSize := float32(8.0)
	if next.scriptLevel > 1 {
		minSize = 7.0
	}
	next.fontSize = max32(c.fontSize*scale, minSize)
	return next
}

func (c layoutCtx) fracChildCtx(mode FracStyle) layoutCtx {
	next := c
	useDisp := c.display
	if mode == FracDisplay {
		useDisp = true
	} else if mode == FracText {
		useDisp = false
	}
	if useDisp {
		next.display = false
		next.fontSize = max32(c.fontSize*0.92, 9.0)
	} else {
		next = c.scriptCtx()
	}
	return next
}

// Layout parses tex and computes deterministic box-and-glue layout metrics.
func Layout(tex string, st Style) *Box {
	node, _ := Parse(tex)
	return LayoutNode(node, st)
}

// LayoutNode lays out an already-parsed AST Node under Style st.
func LayoutNode(node *Node, st Style) *Box {
	if st.FontSize <= 0 {
		st.FontSize = 16
	}
	ctx := layoutCtx{
		st:       st,
		fontSize: st.FontSize,
		display:  st.Display,
	}
	b := layoutNode(node, ctx)
	if b == nil {
		b = &Box{}
	}
	// Guarantee non-negative dimensions and sensible minimum box height for empty/streaming formulas.
	if b.Width < 0 {
		b.Width = 0
	}
	if b.Height <= 0 && b.Depth <= 0 {
		b.Height = 0.75 * st.FontSize
		b.Depth = 0.20 * st.FontSize
	}
	if b.Width <= 0 && strings.TrimSpace(nodePreview(node)) == "" {
		b.Width = 0.25 * st.FontSize
	}
	return b
}

func nodePreview(n *Node) string {
	if n == nil {
		return ""
	}
	if n.Text != "" {
		return n.Text
	}
	if len(n.Children) > 0 {
		return "x"
	}
	if n.Num != nil || n.Den != nil || n.Base != nil || n.Radicand != nil || len(n.Rows) > 0 {
		return "x"
	}
	return ""
}

func layoutNode(n *Node, ctx layoutCtx) *Box {
	if n == nil {
		return &Box{Height: 0.70 * ctx.fontSize, Depth: 0.18 * ctx.fontSize}
	}
	switch n.Kind {
	case NodeRow:
		return layoutRow(n.Children, ctx)
	case NodeSymbol:
		return layoutSymbol(n, ctx)
	case NodeSpace:
		return &Box{Width: n.SpaceEm * ctx.fontSize, class: AtomNone}
	case NodeFrac:
		return layoutFrac(n, ctx)
	case NodeScripts:
		return layoutScripts(n, ctx)
	case NodeSqrt:
		return layoutSqrt(n, ctx)
	case NodeAccent:
		return layoutAccent(n, ctx)
	case NodeDelim:
		return layoutDelim(n, ctx)
	case NodeMatrix:
		return layoutMatrix(n, ctx)
	case NodeFont:
		sub := ctx
		sub.fontOverride = n.Font
		return layoutNode(n.Base, sub)
	case NodePhantom:
		inner := layoutNode(n.Base, ctx)
		return &Box{Width: inner.Width, Height: inner.Height, Depth: inner.Depth, class: inner.class}
	case NodeStack:
		return layoutStack(n, ctx)
	case NodeBrace:
		return layoutBrace(n, ctx)
	case NodeStyleSwitch:
		return &Box{class: AtomNone}
	default:
		return &Box{}
	}
}

func layoutRow(children []*Node, ctx layoutCtx) *Box {
	if len(children) == 0 {
		return &Box{Width: 0.22 * ctx.fontSize, Height: 0.65 * ctx.fontSize, Depth: 0.15 * ctx.fontSize}
	}
	curCtx := ctx
	type item struct {
		box     *Box
		isSpace bool
	}
	items := make([]item, 0, len(children))
	for _, ch := range children {
		if ch == nil {
			continue
		}
		if ch.Kind == NodeStyleSwitch {
			curCtx.display = ch.DisplaySwitch
			continue
		}
		b := layoutNode(ch, curCtx)
		items = append(items, item{box: b, isSpace: ch.Kind == NodeSpace})
	}
	if len(items) == 0 {
		return &Box{Width: 0.22 * ctx.fontSize, Height: 0.65 * ctx.fontSize, Depth: 0.15 * ctx.fontSize}
	}

	// Knuth's TeXbook Rule: unary Bin (+, −, ±) becomes Ord at start of list or
	// after Bin, Op, Rel, Open, Punct, and before Rel, Close, Punct, or end of list.
	prevEffective := AtomNone
	classes := make([]AtomClass, len(items))
	for i, it := range items {
		cls := it.box.class
		if it.isSpace {
			classes[i] = AtomNone
			continue
		}
		if cls == AtomBin {
			switch prevEffective {
			case AtomNone, AtomBin, AtomOp, AtomRel, AtomOpen, AtomPunct:
				cls = AtomOrd
			}
		}
		classes[i] = cls
		prevEffective = cls
	}
	nextEffective := AtomNone
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].isSpace {
			continue
		}
		if classes[i] == AtomBin {
			switch nextEffective {
			case AtomNone, AtomRel, AtomClose, AtomPunct:
				classes[i] = AtomOrd
			}
		}
		nextEffective = classes[i]
	}

	out := &Box{class: AtomOrd}
	var cursorX float32
	var maxH, maxD float32
	lastClass := AtomNone
	havePrevAtom := false

	for i, it := range items {
		b := it.box
		if it.isSpace {
			cursorX += b.Width
			continue
		}
		cls := classes[i]
		if havePrevAtom {
			cursorX += interAtomSpace(lastClass, cls, curCtx.scriptLevel > 0) * curCtx.fontSize
		}
		out.appendBox(b, cursorX, 0)
		cursorX += b.Width
		if b.Height > maxH {
			maxH = b.Height
		}
		if b.Depth > maxD {
			maxD = b.Depth
		}
		lastClass = cls
		havePrevAtom = true
	}
	if cursorX < 0 {
		cursorX = 0
	}
	out.Width = cursorX
	out.Height = maxH
	out.Depth = maxD
	if len(items) == 1 && !items[0].isSpace {
		out.class = classes[0]
		out.bigOp = items[0].box.bigOp
		out.integral = items[0].box.integral
		out.limitsDisp = items[0].box.limitsDisp
	}
	return out
}

// interAtomSpace returns Knuth's TeX horizontal glue in em units between two atom classes.
func interAtomSpace(left, right AtomClass, inScript bool) float32 {
	const (
		thin  = 3.0 / 18.0
		med   = 4.0 / 18.0
		thick = 5.0 / 18.0
	)
	switch left {
	case AtomOrd:
		switch right {
		case AtomOp:
			return thin
		case AtomBin:
			if inScript {
				return 0
			}
			return med
		case AtomRel:
			if inScript {
				return 0
			}
			return thick
		case AtomInner:
			if inScript {
				return 0
			}
			return thin
		}
	case AtomOp:
		switch right {
		case AtomOrd, AtomOp:
			return thin
		case AtomRel:
			if inScript {
				return 0
			}
			return thick
		case AtomInner:
			if inScript {
				return 0
			}
			return thin
		}
	case AtomBin:
		if inScript {
			return 0
		}
		switch right {
		case AtomOrd, AtomOp, AtomOpen, AtomInner:
			return med
		}
	case AtomRel:
		if inScript {
			return 0
		}
		switch right {
		case AtomOrd, AtomOp, AtomOpen, AtomInner:
			return thick
		}
	case AtomClose:
		switch right {
		case AtomOp:
			return thin
		case AtomBin:
			if inScript {
				return 0
			}
			return med
		case AtomRel:
			if inScript {
				return 0
			}
			return thick
		case AtomInner:
			if inScript {
				return 0
			}
			return thin
		}
	case AtomPunct:
		if inScript {
			return 0
		}
		return thin
	case AtomInner:
		switch right {
		case AtomOp:
			return thin
		case AtomOrd, AtomOpen, AtomPunct, AtomInner:
			if inScript {
				return 0
			}
			return thin
		case AtomBin:
			if inScript {
				return 0
			}
			return med
		case AtomRel:
			if inScript {
				return 0
			}
			return thick
		}
	}
	return 0
}

func layoutSymbol(n *Node, ctx layoutCtx) *Box {
	txt := n.Text
	fv := n.Font
	if ctx.fontOverride != FontDefault && fv == FontDefault {
		fv = ctx.fontOverride
		if fv == FontBlackboard || fv == FontCal || fv == FontFraktur {
			txt = applyMathAlphabet(txt, fv)
		}
	}

	fs := ctx.fontSize
	if n.BigOp {
		if ctx.display {
			fs *= 1.48
		} else {
			fs *= 1.18
		}
	}

	italic, bold, mono := resolveFontFlags(txt, fv, n.ForceUpright)
	w, asc, desc := measureGlyphRun(txt, fs, italic, bold, mono, ctx.st.MeasureText)

	// Center big operators (\sum, \prod, \int) symmetrically on the math axis!
	var dy float32
	if n.BigOp {
		mid := (asc - desc) * 0.5
		dy = mid - ctx.axisHeight()
		asc -= dy
		desc += dy
		if asc < 0 {
			asc = 0
		}
		if desc < 0 {
			desc = 0
		}
	}

	return &Box{
		Width:      w,
		Height:     asc,
		Depth:      desc,
		class:      n.Class,
		bigOp:      n.BigOp,
		integral:   n.Integral,
		limitsDisp: n.LimitsInDisplay,
		ops: []drawOp{{
			kind:     opText,
			text:     txt,
			dx:       0,
			dy:       dy,
			width:    w,
			fontSize: fs,
			italic:   italic,
			bold:     bold,
			mono:     mono,
			monoFont: ctx.st.MonoFont,
		}},
	}
}

func resolveFontFlags(txt string, fv FontVariant, forceUpright bool) (italic, bold, mono bool) {
	switch fv {
	case FontRoman, FontText, FontBlackboard, FontCal, FontFraktur:
		return false, false, false
	case FontItalic, FontTextItalic:
		return true, false, false
	case FontBold:
		return !forceUpright && hasVariableLetter(txt), true, false
	case FontTextBold:
		return false, true, false
	case FontMono:
		return false, false, true
	default:
		if forceUpright {
			return false, false, false
		}
		return hasVariableLetter(txt), false, false
	}
}

func hasVariableLetter(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= 'α' && r <= 'ω') || r == 'ϑ' || r == 'ϕ' || r == 'ϖ' || r == 'ϱ' || r == 'ϵ' {
			return true
		}
	}
	return false
}

// measureGlyphRun computes accurate headless advance width, ascent, and descent
// when MeasureText is nil, or delegates to MeasureText when provided.
func measureGlyphRun(s string, fontSize float32, italic, bold, mono bool, measure func(string, float32, bool, bool) (float32, float32, float32)) (w, ascent, descent float32) {
	if s == "" {
		return 0, 0.72 * fontSize, 0.18 * fontSize
	}
	if measure != nil {
		mw, ma, md := measure(s, fontSize, italic, bold)
		if mw > 0 {
			return mw, max32(ma, 0.5*fontSize), max32(md, 0)
		}
	}

	ascent = 0.78 * fontSize
	descent = 0.22 * fontSize
	hasDescender := false

	for _, r := range s {
		if mono {
			w += 0.61 * fontSize
		} else {
			w += runeWidthFactor(r) * fontSize
		}
		switch r {
		case 'g', 'j', 'p', 'q', 'y', 'Q', '(', ')', '[', ']', '{', '}', '|', '‖', '/',
			'β', 'γ', 'ζ', 'η', 'μ', 'ξ', 'ρ', 'φ', 'ϕ', 'χ', 'ψ', '∫', '∬', '∭', '∮', '∑', '∏', ',':
			hasDescender = true
		}
	}
	if !hasDescender {
		descent = 0.10 * fontSize
	}
	if bold {
		w *= 1.05
	}
	if italic {
		// Small italic overhang cushion so superscripts/delimiters never collide with italic tips.
		w += 0.04 * fontSize
	}
	return w, ascent, descent
}

func runeWidthFactor(r rune) float32 {
	switch r {
	case ' ':
		return 0.28
	case 'i', 'l', '!', '.', ',', ':', ';', '\'', '|', '′', 'ι':
		return 0.31
	case 'j', 'I', '(', ')', '[', ']', '{', '}':
		return 0.36
	case 'f', 'r', 't', '/', '″', '⋅', '∘':
		return 0.42
	case '1':
		return 0.53
	case '0', '2', '3', '4', '5', '6', '7', '8', '9':
		return 0.58
	case 'c', 'e', 's', 'z', 'v', 'x':
		return 0.51
	case 'a', 'b', 'd', 'g', 'h', 'k', 'n', 'o', 'p', 'q', 'u', 'y':
		return 0.56
	case 'm', 'w':
		return 0.82
	case 'M', 'W':
		return 0.89
	case 'A', 'B', 'C', 'D', 'E', 'F', 'G', 'H', 'K', 'N', 'O', 'P', 'Q', 'R', 'S', 'T', 'U', 'V', 'X', 'Y', 'Z':
		return 0.69
	case 'J', 'L':
		return 0.58
	case '⟶', '⟵', '⟷', '⟹', '⟸', '⟺', '⟼':
		return 1.18
	case '∫', '∮':
		return 0.54
	case '∬':
		return 0.78
	case '∭':
		return 1.02
	case '∑', '∏', '∐', '⋃', '⋂', '⨁', '⨂':
		return 0.84
	case '+', '−', '=', '<', '>', '≤', '≥', '≠', '≈', '≡', '∼', '≃', '≅', '±', '∓', '×', '÷',
		'∈', '∉', '⊂', '⊃', '⊆', '⊇', '∪', '∩', '→', '←', '↔', '↦', '⇒', '⇐', '⇔', '∞', '∝':
		return 0.66
	case '…', '⋯':
		return 0.85
	}
	if r >= 'α' && r <= 'ω' {
		return 0.59
	}
	if r >= 'Γ' && r <= 'Ω' {
		return 0.69
	}
	if r >= 0x2100 && r <= 0x214F {
		return 0.72 // ℝ, ℂ, ℒ, ℋ, etc.
	}
	if r >= 0x1D400 && r <= 0x1D7FF {
		return 0.72 // SMP mathematical alphabets
	}
	if unicode.Is(unicode.Han, r) || r >= 0x2E80 {
		return 1.0
	}
	return 0.60
}

func layoutFrac(n *Node, ctx layoutCtx) *Box {
	childCtx := ctx.fracChildCtx(n.FracMode)
	numBox := layoutNode(n.Num, childCtx)
	denBox := layoutNode(n.Den, childCtx)

	axis := ctx.axisHeight()
	strokeW := ctx.strokeWidth()
	padX := 0.14 * ctx.fontSize
	if !n.HasBar {
		padX = 0.08 * ctx.fontSize
	}
	innerW := max32(numBox.Width, denBox.Width) + 2*padX

	gapNum := 0.16 * ctx.fontSize
	gapDen := 0.16 * ctx.fontSize
	if ctx.display || n.FracMode == FracDisplay {
		gapNum = 0.22 * ctx.fontSize
		gapDen = 0.22 * ctx.fontSize
	}

	// Place numerator baseline above axis + strokeW/2 + gapNum + numBox.Depth.
	numBaseDY := -(axis + strokeW*0.5 + gapNum + numBox.Depth)
	// Place denominator baseline below axis - strokeW/2 - gapDen - denBox.Height.
	denBaseDY := -(axis - strokeW*0.5 - gapDen - denBox.Height)

	core := &Box{
		Width:  innerW,
		Height: max32(-numBaseDY+numBox.Height, axis+strokeW),
		Depth:  max32(denBaseDY+denBox.Depth, 0),
		class:  AtomInner,
	}
	core.appendBox(numBox, (innerW-numBox.Width)*0.5, numBaseDY)
	core.appendBox(denBox, (innerW-denBox.Width)*0.5, denBaseDY)
	if n.HasBar {
		core.ops = append(core.ops, drawOp{
			kind:    opLine,
			x0:      0.04 * ctx.fontSize,
			y0:      -axis,
			x1:      innerW - 0.04*ctx.fontSize,
			y1:      -axis,
			strokeW: strokeW,
		})
	}

	if n.LeftDelim != "" || n.RightDelim != "" {
		return wrapWithDelimiters(core, n.LeftDelim, n.RightDelim, 0, AtomInner, ctx)
	}
	return core
}

func layoutScripts(n *Node, ctx layoutCtx) *Box {
	baseBox := layoutNode(n.Base, ctx)
	if n.Sub == nil && n.Sup == nil {
		return baseBox
	}
	sCtx := ctx.scriptCtx()
	var subBox, supBox *Box
	if n.Sub != nil {
		subBox = layoutNode(n.Sub, sCtx)
	}
	if n.Sup != nil {
		supBox = layoutNode(n.Sup, sCtx)
	}

	// A brace's label is always centered on the brace, also in inline math.
	onBrace := n.Base != nil && n.Base.Kind == NodeBrace
	useLimits := n.Limits == LimitAboveBelow ||
		(n.Limits == LimitAuto && (onBrace || ctx.display && baseBox.limitsDisp))

	if useLimits {
		maxW := baseBox.Width
		if supBox != nil && supBox.Width > maxW {
			maxW = supBox.Width
		}
		if subBox != nil && subBox.Width > maxW {
			maxW = subBox.Width
		}
		out := &Box{
			Width:  maxW,
			Height: baseBox.Height,
			Depth:  baseBox.Depth,
			class:  baseBox.class,
		}
		out.appendBox(baseBox, (maxW-baseBox.Width)*0.5, 0)
		gap := 0.12 * ctx.fontSize
		if supBox != nil {
			supDY := -(baseBox.Height + gap + supBox.Depth)
			out.appendBox(supBox, (maxW-supBox.Width)*0.5, supDY)
			out.Height = -supDY + supBox.Height
		}
		if subBox != nil {
			subDY := baseBox.Depth + gap + subBox.Height
			out.appendBox(subBox, (maxW-subBox.Width)*0.5, subDY)
			out.Depth = subDY + subBox.Depth
		}
		return out
	}

	// Side subscript / superscript placement.
	supShift := float32(0)
	if supBox != nil {
		minSup := 0.40 * ctx.fontSize
		if ctx.display {
			minSup = 0.45 * ctx.fontSize
		}
		supShift = max32(minSup, baseBox.Height-0.30*sCtx.fontSize)
	}
	subShift := float32(0)
	if subBox != nil {
		subShift = max32(0.20*ctx.fontSize, baseBox.Depth+0.20*sCtx.fontSize)
	}

	// Prevent vertical collision when both Sub and Sup exist simultaneously.
	if supBox != nil && subBox != nil {
		minClearance := 0.14 * ctx.fontSize
		supBot := -supShift + supBox.Depth
		subTop := subShift - subBox.Height
		overlap := (supBot + minClearance) - subTop
		if overlap > 0 {
			supShift += overlap * 0.55
			subShift += overlap * 0.45
		}
	}

	out := &Box{
		Height: baseBox.Height,
		Depth:  baseBox.Depth,
		class:  baseBox.class,
	}
	out.appendBox(baseBox, 0, 0)

	scriptPad := 0.03 * ctx.fontSize
	supX := baseBox.Width + scriptPad
	subX := baseBox.Width + scriptPad
	if baseBox.integral {
		// Tuck integral subscript neatly toward the lower hook of ∫.
		subX = max32(baseBox.Width*0.72, baseBox.Width-0.16*ctx.fontSize)
		supX = baseBox.Width + 0.05*ctx.fontSize
	}

	rightEdge := baseBox.Width
	if supBox != nil {
		out.appendBox(supBox, supX, -supShift)
		if h := supShift + supBox.Height; h > out.Height {
			out.Height = h
		}
		if d := -supShift + supBox.Depth; d > out.Depth {
			out.Depth = d
		}
		if supX+supBox.Width > rightEdge {
			rightEdge = supX + supBox.Width
		}
	}
	if subBox != nil {
		out.appendBox(subBox, subX, subShift)
		if d := subShift + subBox.Depth; d > out.Depth {
			out.Depth = d
		}
		if h := -subShift + subBox.Height; h > out.Height {
			out.Height = h
		}
		if subX+subBox.Width > rightEdge {
			rightEdge = subX + subBox.Width
		}
	}
	out.Width = rightEdge + 0.03*ctx.fontSize
	return out
}

func layoutStack(n *Node, ctx layoutCtx) *Box {
	baseBox := layoutNode(n.Base, ctx)
	sCtx := ctx.scriptCtx()
	maxW := baseBox.Width
	var supBox, subBox *Box
	if n.Sup != nil {
		supBox = layoutNode(n.Sup, sCtx)
		if supBox.Width > maxW {
			maxW = supBox.Width
		}
	}
	if n.Sub != nil {
		subBox = layoutNode(n.Sub, sCtx)
		if subBox.Width > maxW {
			maxW = subBox.Width
		}
	}
	out := &Box{
		Width:  maxW,
		Height: baseBox.Height,
		Depth:  baseBox.Depth,
		class:  n.Class,
	}
	out.appendBox(baseBox, (maxW-baseBox.Width)*0.5, 0)
	gap := 0.12 * ctx.fontSize
	if supBox != nil {
		dy := -(baseBox.Height + gap + supBox.Depth)
		out.appendBox(supBox, (maxW-supBox.Width)*0.5, dy)
		out.Height = -dy + supBox.Height
	}
	if subBox != nil {
		dy := baseBox.Depth + gap + subBox.Height
		out.appendBox(subBox, (maxW-subBox.Width)*0.5, dy)
		out.Depth = dy + subBox.Depth
	}
	return out
}

// layoutBrace draws a horizontal curly brace along the full width of the base,
// below it (\underbrace) or above it (\overbrace).
func layoutBrace(n *Node, ctx layoutCtx) *Box {
	baseBox := layoutNode(n.Base, ctx)
	strokeW := ctx.strokeWidth()
	w := max32(baseBox.Width, 0.90*ctx.fontSize)
	gap := 0.10 * ctx.fontSize
	braceH := 0.34 * ctx.fontSize

	out := &Box{
		Width:  w,
		Height: baseBox.Height,
		Depth:  baseBox.Depth,
		class:  n.Class,
	}
	out.appendBox(baseBox, (w-baseBox.Width)*0.5, 0)

	y := baseBox.Depth + gap
	if n.BraceOver {
		y = -(baseBox.Height + gap + braceH)
		out.Height = -y + strokeW*0.5
	} else {
		out.Depth = y + braceH + strokeW*0.5
	}
	out.ops = append(out.ops, drawOp{
		kind:    opHBrace,
		dx:      0,
		dy:      y,
		width:   w,
		amp:     braceH,
		strokeW: strokeW,
		over:    n.BraceOver,
	})
	return out
}

func layoutSqrt(n *Node, ctx layoutCtx) *Box {
	radBox := layoutNode(n.Radicand, ctx)
	strokeW := ctx.strokeWidth()
	topGap := 0.15*ctx.fontSize + strokeW
	padRight := 0.10 * ctx.fontSize
	padLeft := 0.06 * ctx.fontSize

	topY := -(radBox.Height + topGap)
	botY := radBox.Depth + 0.05*ctx.fontSize
	totalH := botY - topY

	surdW := clamp32(0.32*totalH, 0.55*ctx.fontSize, 0.95*ctx.fontSize)
	var degBox *Box
	var leftPrefix float32
	if n.Degree != nil {
		dCtx := ctx.scriptCtx().scriptCtx()
		degBox = layoutNode(n.Degree, dCtx)
		if extra := degBox.Width - surdW*0.48; extra > 0 {
			leftPrefix = extra
		}
	}

	out := &Box{
		Width:  leftPrefix + surdW + padLeft + radBox.Width + padRight,
		Height: -topY + strokeW,
		Depth:  botY,
		class:  AtomOrd,
	}

	if degBox != nil {
		midY := topY + totalH*0.52
		degDY := midY - 0.12*totalH - degBox.Depth
		out.appendBox(degBox, leftPrefix+surdW*0.48-degBox.Width, degDY)
		if h := -degDY + degBox.Height; h > out.Height {
			out.Height = h
		}
	}

	radX := leftPrefix + surdW + padLeft
	out.appendBox(radBox, radX, 0)

	// Radical checkmark + vinculum overbar polyline.
	sx := leftPrefix
	entryY := topY + totalH*0.56
	tickTopY := topY + totalH*0.48
	out.ops = append(out.ops, drawOp{
		kind:    opPolyline,
		strokeW: strokeW,
		pts: [][2]float32{
			{sx + 0.04*surdW, entryY},
			{sx + 0.20*surdW, tickTopY},
			{sx + 0.48*surdW, botY},
			{sx + surdW, topY},
			{out.Width - 0.02*ctx.fontSize, topY},
		},
	})
	return out
}

func layoutAccent(n *Node, ctx layoutCtx) *Box {
	baseBox := layoutNode(n.Base, ctx)
	strokeW := ctx.strokeWidth()
	w := max32(baseBox.Width, 0.38*ctx.fontSize)
	out := &Box{
		Width:  w,
		Height: baseBox.Height,
		Depth:  baseBox.Depth,
		class:  baseBox.class,
	}
	baseX := (w - baseBox.Width) * 0.5
	out.appendBox(baseBox, baseX, 0)

	cx := w * 0.5
	gap := 0.11 * ctx.fontSize
	top := -baseBox.Height - gap

	switch n.Accent {
	case AccentDot:
		r := max32(1.15, 0.065*ctx.fontSize)
		cy := top - r
		out.ops = append(out.ops, drawOp{kind: opCircle, x0: cx, y0: cy, r: r})
		out.Height = -(cy - r) + 0.04*ctx.fontSize
	case AccentDDot:
		r := max32(1.1, 0.062*ctx.fontSize)
		cy := top - r
		sep := max32(2.6*r, 0.14*ctx.fontSize)
		out.ops = append(out.ops,
			drawOp{kind: opCircle, x0: cx - sep*0.5, y0: cy, r: r},
			drawOp{kind: opCircle, x0: cx + sep*0.5, y0: cy, r: r},
		)
		out.Height = -(cy - r) + 0.04*ctx.fontSize
	case AccentBar, AccentOverline:
		span := w * 0.80
		if n.Accent == AccentOverline {
			span = w
		}
		x0 := cx - span*0.5
		x1 := cx + span*0.5
		y := top - strokeW*0.5
		out.ops = append(out.ops, drawOp{kind: opLine, x0: x0, y0: y, x1: x1, y1: y, strokeW: strokeW})
		out.Height = -y + strokeW
	case AccentUnderline:
		y := baseBox.Depth + gap + strokeW*0.5
		out.ops = append(out.ops, drawOp{kind: opLine, x0: 0, y0: y, x1: w, y1: y, strokeW: strokeW})
		out.Depth = y + strokeW
	case AccentHat, AccentWideHat:
		span := clamp32(w*0.76, 0.34*ctx.fontSize, 0.65*ctx.fontSize)
		if n.Accent == AccentWideHat {
			span = max32(w*0.92, 0.45*ctx.fontSize)
		}
		hatH := 0.16 * ctx.fontSize
		apexY := top - hatH
		out.ops = append(out.ops, drawOp{
			kind:    opPolyline,
			strokeW: strokeW,
			pts: [][2]float32{
				{cx - span*0.5, top},
				{cx, apexY},
				{cx + span*0.5, top},
			},
		})
		out.Height = -apexY + strokeW
	case AccentVec:
		span := max32(w*0.86, 0.44*ctx.fontSize)
		x0 := cx - span*0.5
		x1 := cx + span*0.5
		head := max32(0.13*ctx.fontSize, 2.2)
		y := top - head*0.55
		out.ops = append(out.ops,
			drawOp{kind: opLine, x0: x0, y0: y, x1: x1, y1: y, strokeW: strokeW},
			drawOp{
				kind:    opPolyline,
				strokeW: strokeW,
				pts: [][2]float32{
					{x1 - head, y - head*0.65},
					{x1, y},
					{x1 - head, y + head*0.65},
				},
			},
		)
		out.Height = -(y - head*0.75) + strokeW
	case AccentTilde, AccentWideTilde:
		span := clamp32(w*0.82, 0.38*ctx.fontSize, 0.72*ctx.fontSize)
		if n.Accent == AccentWideTilde {
			span = max32(w*0.94, 0.48*ctx.fontSize)
		}
		amp := max32(0.065*ctx.fontSize, 1.1)
		y := top - amp
		out.ops = append(out.ops, drawOp{
			kind:    opTilde,
			dx:      cx - span*0.5,
			dy:      y,
			width:   span,
			amp:     amp,
			strokeW: strokeW,
		})
		out.Height = -(y - amp) + strokeW
	}
	return out
}

func layoutDelim(n *Node, ctx layoutCtx) *Box {
	if n.DelimScale > 0 && n.Base == nil {
		// Standalone sized delimiter (\big(, \Big|, \middle|, ...).
		axis := ctx.axisHeight()
		half := 0.50 * ctx.fontSize * n.DelimScale
		dummy := &Box{Height: axis + half, Depth: max32(half-axis, 0)}
		cls := n.Class
		if cls == AtomNone {
			cls = AtomOrd
		}
		b := wrapWithDelimiters(dummy, n.LeftDelim, ".", n.DelimScale, cls, ctx)
		if n.IsMiddle {
			for i := range b.ops {
				if b.ops[i].kind == opDelim {
					b.ops[i].isMiddle = true
				}
			}
		}
		return b
	}
	inner := layoutNode(n.Base, ctx)
	out := wrapWithDelimiters(inner, n.LeftDelim, n.RightDelim, n.DelimScale, AtomInner, ctx)
	// Stretch any inner \middle delimiter ops to match the enclosing \left...\right span.
	if len(out.ops) > 0 {
		var spanTop, spanBot float32
		foundOuter := false
		for _, op := range out.ops {
			if op.kind == opDelim && !op.isMiddle {
				spanTop, spanBot = op.topY, op.botY
				foundOuter = true
				break
			}
		}
		if foundOuter {
			for i := range out.ops {
				if out.ops[i].kind == opDelim && out.ops[i].isMiddle {
					out.ops[i].topY = spanTop
					out.ops[i].botY = spanBot
					out.ops[i].isMiddle = false
				}
			}
		}
	}
	return out
}

func wrapWithDelimiters(inner *Box, left, right string, fixedScale float32, cls AtomClass, ctx layoutCtx) *Box {
	if inner == nil {
		inner = &Box{}
	}
	axis := ctx.axisHeight()
	// Make stretchy delimiters symmetric around the math axis (Knuth TeX rule).
	extAbove := inner.Height - axis
	extBelow := inner.Depth + axis
	halfSpan := max32(max32(extAbove, extBelow)+0.06*ctx.fontSize, 0.52*ctx.fontSize)
	if fixedScale > 0 {
		halfSpan = max32(halfSpan, 0.50*ctx.fontSize*fixedScale)
	}

	topY := -(axis + halfSpan)
	botY := -(axis - halfSpan)
	totalH := botY - topY
	strokeW := max32(1.05, ctx.fontSize*0.072)

	leftW := delimiterWidth(left, totalH, ctx.fontSize)
	rightW := delimiterWidth(right, totalH, ctx.fontSize)
	innerPad := float32(0)
	if leftW > 0 {
		innerPad += 0.05 * ctx.fontSize
	}
	rightPad := float32(0)
	if rightW > 0 {
		rightPad += 0.05 * ctx.fontSize
	}

	out := &Box{
		Width:  leftW + innerPad + inner.Width + rightPad + rightW,
		Height: max32(-topY, inner.Height),
		Depth:  max32(botY, inner.Depth),
		class:  cls,
	}
	if leftW > 0 {
		out.ops = append(out.ops, drawOp{
			kind:    opDelim,
			delim:   left,
			dx:      0,
			topY:    topY,
			botY:    botY,
			width:   leftW,
			strokeW: strokeW,
		})
	}
	if inner.Width > 0 || len(inner.ops) > 0 {
		out.appendBox(inner, leftW+innerPad, 0)
	}
	if rightW > 0 {
		out.ops = append(out.ops, drawOp{
			kind:    opDelim,
			delim:   right,
			dx:      leftW + innerPad + inner.Width + rightPad,
			topY:    topY,
			botY:    botY,
			width:   rightW,
			strokeW: strokeW,
		})
	}
	return out
}

func delimiterWidth(delim string, totalH, fontSize float32) float32 {
	if delim == "" || delim == "." {
		return 0
	}
	switch delim {
	case "|":
		return 0.26 * fontSize
	case "‖":
		return 0.42 * fontSize
	case "(", ")":
		return clamp32(0.22*totalH, 0.36*fontSize, 0.72*fontSize)
	case "[", "]", "⌊", "⌋", "⌈", "⌉":
		return clamp32(0.20*totalH, 0.34*fontSize, 0.62*fontSize)
	case "{", "}":
		return clamp32(0.25*totalH, 0.42*fontSize, 0.78*fontSize)
	case "⟨", "⟩", "/", `\`:
		return clamp32(0.24*totalH, 0.38*fontSize, 0.72*fontSize)
	default:
		return 0.45 * fontSize
	}
}

func layoutMatrix(n *Node, ctx layoutCtx) *Box {
	env := n.Text
	numRows := len(n.Rows)
	if numRows == 0 {
		return &Box{Width: 0.4 * ctx.fontSize, Height: 0.7 * ctx.fontSize, Depth: 0.2 * ctx.fontSize}
	}
	numCols := 0
	for _, r := range n.Rows {
		if len(r) > numCols {
			numCols = len(r)
		}
	}
	if numCols == 0 {
		numCols = 1
	}

	cellCtx := ctx
	switch env {
	case "aligned", "align", "align*", "gathered", "gather", "gather*", "split":
		cellCtx.display = true
	case "substack", "smallmatrix":
		cellCtx = ctx.scriptCtx()
	default:
		cellCtx.display = false
	}

	cells := make([][]*Box, numRows)
	colW := make([]float32, numCols)
	rowAsc := make([]float32, numRows)
	rowDesc := make([]float32, numRows)

	minRowAsc := 0.72 * cellCtx.fontSize
	minRowDesc := 0.22 * cellCtx.fontSize

	for r := 0; r < numRows; r++ {
		cells[r] = make([]*Box, numCols)
		rowAsc[r] = minRowAsc
		rowDesc[r] = minRowDesc
		for c := 0; c < len(n.Rows[r]); c++ {
			cb := layoutNode(n.Rows[r][c], cellCtx)
			cells[r][c] = cb
			if cb.Width > colW[c] {
				colW[c] = cb.Width
			}
			if cb.Height > rowAsc[r] {
				rowAsc[r] = cb.Height
			}
			if cb.Depth > rowDesc[r] {
				rowDesc[r] = cb.Depth
			}
		}
	}

	rowGap := 0.32 * cellCtx.fontSize
	if env == "aligned" || env == "align" || env == "align*" || env == "cases" {
		rowGap = 0.42 * cellCtx.fontSize
	} else if env == "substack" {
		rowGap = 0.14 * cellCtx.fontSize
	}

	colX := make([]float32, numCols)
	var gridW float32
	for c := 0; c < numCols; c++ {
		colX[c] = gridW
		gridW += colW[c]
		if c+1 < numCols {
			switch env {
			case "aligned", "align", "align*", "split":
				if c%2 == 0 {
					gridW += 0.04 * cellCtx.fontSize // right-hand "&= ..." attaches cleanly
				} else {
					gridW += 1.10 * cellCtx.fontSize
				}
			case "cases":
				gridW += 0.85 * cellCtx.fontSize
			default:
				gridW += 0.65 * cellCtx.fontSize
			}
		}
	}

	var gridH float32
	for r := 0; r < numRows; r++ {
		gridH += rowAsc[r] + rowDesc[r]
		if r+1 < numRows {
			gridH += rowGap
		}
	}

	axis := ctx.axisHeight()
	gridTopY := -(axis + gridH*0.5)
	gridBotY := gridTopY + gridH

	grid := &Box{
		Width:  gridW,
		Height: max32(-gridTopY, 0),
		Depth:  max32(gridBotY, 0),
		class:  AtomInner,
	}

	curY := gridTopY
	for r := 0; r < numRows; r++ {
		baseDY := curY + rowAsc[r]
		for c := 0; c < numCols; c++ {
			cb := cells[r][c]
			if cb == nil {
				continue
			}
			var cx float32
			switch env {
			case "cases":
				cx = colX[c] // left-aligned columns
			case "aligned", "align", "align*", "split":
				if c%2 == 0 {
					cx = colX[c] + (colW[c] - cb.Width) // right-aligned LHS
				} else {
					cx = colX[c] // left-aligned RHS
				}
			default:
				cx = colX[c] + (colW[c]-cb.Width)*0.5 // centered matrix column
			}
			grid.appendBox(cb, cx, baseDY)
		}
		curY += rowAsc[r] + rowDesc[r] + rowGap
	}

	switch env {
	case "pmatrix", "pmatrix*":
		return wrapWithDelimiters(grid, "(", ")", 0, AtomInner, ctx)
	case "bmatrix", "bmatrix*":
		return wrapWithDelimiters(grid, "[", "]", 0, AtomInner, ctx)
	case "Bmatrix", "Bmatrix*":
		return wrapWithDelimiters(grid, "{", "}", 0, AtomInner, ctx)
	case "vmatrix", "vmatrix*":
		return wrapWithDelimiters(grid, "|", "|", 0, AtomInner, ctx)
	case "Vmatrix", "Vmatrix*":
		return wrapWithDelimiters(grid, "‖", "‖", 0, AtomInner, ctx)
	case "cases", "dcases":
		return wrapWithDelimiters(grid, "{", ".", 0, AtomInner, ctx)
	case "rcases":
		return wrapWithDelimiters(grid, ".", "}", 0, AtomInner, ctx)
	default:
		return grid
	}
}

func max32(a, b float32) float32 {
	if a > b {
		return a
	}
	return b
}

func min32(a, b float32) float32 {
	if a < b {
		return a
	}
	return b
}

func clamp32(v, lo, hi float32) float32 {
	if math.IsNaN(float64(v)) {
		return lo
	}
	return min32(max32(v, lo), hi)
}
