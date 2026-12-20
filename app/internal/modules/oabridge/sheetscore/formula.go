package sheetscore

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Recalculate evaluates all formulas across all sheets in the Workbook,
// caching evaluated values in Cell.Cached and marking circular references with #CYCLE!.
func (wb *Workbook) Recalculate() {
	if wb == nil {
		return
	}
	ev := newWorkbookEvaluator(wb)
	for sIdx, sh := range wb.Sheets {
		// Deterministic evaluation order
		coords := make([]CellCoord, 0, len(sh.Cells))
		for coord, cell := range sh.Cells {
			if cell == nil {
				continue
			}
			if strings.TrimSpace(cell.Formula) == "" {
				cell.Cached = cell.Raw
				continue
			}
			coords = append(coords, coord)
		}
		sort.Slice(coords, func(i, j int) bool {
			if coords[i].Row != coords[j].Row {
				return coords[i].Row < coords[j].Row
			}
			return coords[i].Col < coords[j].Col
		})
		for _, coord := range coords {
			val := ev.evalCell(sIdx, coord.Row, coord.Col)
			sh.Cells[coord].Cached = val
		}
	}
}

// ---------- Dependency & Cycle-Detecting Evaluator ----------

type visitState uint8

const (
	stateUnvisited visitState = iota
	stateVisiting
	stateVisited
)

type fullCellKey struct {
	sheetIdx int
	row      int
	col      int
}

type workbookEvaluator struct {
	wb       *Workbook
	states   map[fullCellKey]visitState
	memo     map[fullCellKey]Value
	astCache map[string]astResult
	now      time.Time
}

type astResult struct {
	node exprNode
	err  string
}

func newWorkbookEvaluator(wb *Workbook) *workbookEvaluator {
	return &workbookEvaluator{
		wb:       wb,
		states:   make(map[fullCellKey]visitState),
		memo:     make(map[fullCellKey]Value),
		astCache: make(map[string]astResult),
		now:      time.Now(),
	}
}

func (ev *workbookEvaluator) evalCell(sheetIdx, row, col int) Value {
	if sheetIdx < 0 || sheetIdx >= len(ev.wb.Sheets) {
		return ErrVal("#REF!")
	}
	if row < 0 || col < 0 {
		return ErrVal("#REF!")
	}
	sh := ev.wb.Sheets[sheetIdx]
	cell := sh.Cells[CellCoord{Row: row, Col: col}]
	if cell == nil {
		return EmptyVal()
	}
	fText := strings.TrimSpace(cell.Formula)
	if fText == "" {
		return cell.Raw
	}

	key := fullCellKey{sheetIdx: sheetIdx, row: row, col: col}
	switch ev.states[key] {
	case stateVisiting:
		return ErrVal("#CYCLE!")
	case stateVisited:
		return ev.memo[key]
	}

	ev.states[key] = stateVisiting
	parsed, ok := ev.astCache[fText]
	if !ok {
		node, perr := parseFormulaString(fText)
		parsed = astResult{node: node, err: perr}
		ev.astCache[fText] = parsed
	}

	var result Value
	if parsed.err != "" {
		result = ErrVal(parsed.err)
	} else {
		ctx := evalContext{
			ev:       ev,
			sheetIdx: sheetIdx,
			row:      row,
			col:      col,
		}
		rv := parsed.node.eval(ctx)
		result = rv.toScalar(ctx)
	}

	ev.states[key] = stateVisited
	ev.memo[key] = result
	return result
}

type evalContext struct {
	ev       *workbookEvaluator
	sheetIdx int
	row      int
	col      int
}

// runtimeVal represents either a scalar Value or a 2D range/array during formula evaluation.
type runtimeVal struct {
	isRange  bool
	scalar   Value
	sheetIdx int // >= 0 for worksheet range, -1 for literal matrix
	r1, c1   int
	r2, c2   int
	matrix   [][]Value
}

func scalarRV(v Value) runtimeVal {
	return runtimeVal{scalar: v}
}

func errRV(code string) runtimeVal {
	return runtimeVal{scalar: ErrVal(code)}
}

func (rv runtimeVal) isError() (string, bool) {
	if !rv.isRange && rv.scalar.Kind == ValError {
		return rv.scalar.Str, true
	}
	return "", false
}

func (rv runtimeVal) dims() (rows, cols int) {
	if !rv.isRange {
		return 1, 1
	}
	if rv.sheetIdx < 0 {
		rows = len(rv.matrix)
		if rows > 0 {
			cols = len(rv.matrix[0])
		}
		return rows, cols
	}
	return rv.r2 - rv.r1 + 1, rv.c2 - rv.c1 + 1
}

func (rv runtimeVal) at(ctx evalContext, dr, dc int) Value {
	if !rv.isRange {
		return rv.scalar
	}
	if rv.sheetIdx < 0 {
		if dr >= 0 && dr < len(rv.matrix) && dc >= 0 && dc < len(rv.matrix[dr]) {
			return rv.matrix[dr][dc]
		}
		return ErrVal("#REF!")
	}
	return ctx.ev.evalCell(rv.sheetIdx, rv.r1+dr, rv.c1+dc)
}

func (rv runtimeVal) toScalar(ctx evalContext) Value {
	if !rv.isRange {
		return rv.scalar
	}
	rows, cols := rv.dims()
	if rows <= 0 || cols <= 0 {
		return EmptyVal()
	}
	if rows == 1 && cols == 1 {
		return rv.at(ctx, 0, 0)
	}
	// Implicit intersection: single column intersecting current row, or single row intersecting current col
	if rv.sheetIdx == ctx.sheetIdx {
		if cols == 1 && ctx.row >= rv.r1 && ctx.row <= rv.r2 {
			return rv.at(ctx, ctx.row-rv.r1, 0)
		}
		if rows == 1 && ctx.col >= rv.c1 && ctx.col <= rv.c2 {
			return rv.at(ctx, 0, ctx.col-rv.c1)
		}
	}
	return rv.at(ctx, 0, 0)
}

// forEachNonEmpty visits cells efficiently, skipping blank cells outside sheet bounds for huge ranges.
func (rv runtimeVal) forEachCell(ctx evalContext, includeAllBlanks bool, fn func(v Value) bool) {
	if !rv.isRange {
		fn(rv.scalar)
		return
	}
	if rv.sheetIdx < 0 {
		for _, row := range rv.matrix {
			for _, v := range row {
				if !fn(v) {
					return
				}
			}
		}
		return
	}
	if rv.sheetIdx >= len(ctx.ev.wb.Sheets) {
		fn(ErrVal("#REF!"))
		return
	}
	sh := ctx.ev.wb.Sheets[rv.sheetIdx]
	r2, c2 := rv.r2, rv.c2
	if !includeAllBlanks {
		maxR, maxC, hasAny := sh.ValueBounds()
		if !hasAny {
			return
		}
		if r2 > maxR {
			r2 = maxR
		}
		if c2 > maxC {
			c2 = maxC
		}
	}
	for r := rv.r1; r <= r2; r++ {
		for c := rv.c1; c <= c2; c++ {
			v := ctx.ev.evalCell(rv.sheetIdx, r, c)
			if !includeAllBlanks && v.Kind == ValEmpty {
				continue
			}
			if !fn(v) {
				return
			}
		}
	}
}

// ---------- Formula Lexer ----------

type tokenKind uint8

const (
	tokEOF tokenKind = iota
	tokNumber
	tokString
	tokBool
	tokError
	tokIdent     // function name, cell ref, or unquoted sheet prefix
	tokSheetName // quoted 'Sheet Name' (followed by !)
	tokBang      // !
	tokColon     // :
	tokComma     // ,
	tokSemi      // ;
	tokLParen    // (
	tokRParen    // )
	tokLBrace    // {
	tokRBrace    // }
	tokOp        // + - * / ^ % & = <> < <= > >=
)

type token struct {
	kind tokenKind
	text string
	num  float64
}

func lexFormula(src string) ([]token, string) {
	s := strings.TrimSpace(src)
	s = strings.TrimPrefix(s, "=")
	var toks []token
	i := 0
	n := len(s)

	for i < n {
		ch := s[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			i++
			continue
		}
		switch ch {
		case '(':
			toks = append(toks, token{kind: tokLParen, text: "("})
			i++
		case ')':
			toks = append(toks, token{kind: tokRParen, text: ")"})
			i++
		case '{':
			toks = append(toks, token{kind: tokLBrace, text: "{"})
			i++
		case '}':
			toks = append(toks, token{kind: tokRBrace, text: "}"})
			i++
		case ',':
			toks = append(toks, token{kind: tokComma, text: ","})
			i++
		case ';':
			toks = append(toks, token{kind: tokSemi, text: ";"})
			i++
		case ':':
			toks = append(toks, token{kind: tokColon, text: ":"})
			i++
		case '!':
			toks = append(toks, token{kind: tokBang, text: "!"})
			i++
		case '+', '-', '*', '/', '^', '%', '&', '=':
			toks = append(toks, token{kind: tokOp, text: string(ch)})
			i++
		case '<':
			if i+1 < n && s[i+1] == '>' {
				toks = append(toks, token{kind: tokOp, text: "<>"})
				i += 2
			} else if i+1 < n && s[i+1] == '=' {
				toks = append(toks, token{kind: tokOp, text: "<="})
				i += 2
			} else {
				toks = append(toks, token{kind: tokOp, text: "<"})
				i++
			}
		case '>':
			if i+1 < n && s[i+1] == '=' {
				toks = append(toks, token{kind: tokOp, text: ">="})
				i += 2
			} else {
				toks = append(toks, token{kind: tokOp, text: ">"})
				i++
			}
		case '"':
			// Double-quoted string literal with "" escaping
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				if s[i] == '"' {
					if i+1 < n && s[i+1] == '"' {
						sb.WriteByte('"')
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				sb.WriteByte(s[i])
				i++
			}
			if !closed {
				return nil, "#VALUE!"
			}
			toks = append(toks, token{kind: tokString, text: sb.String()})
		case '\'':
			// Single-quoted sheet name e.g. 'Q1 Data'!B2
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				if s[i] == '\'' {
					if i+1 < n && s[i+1] == '\'' {
						sb.WriteByte('\'')
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				sb.WriteByte(s[i])
				i++
			}
			if !closed {
				return nil, "#NAME?"
			}
			toks = append(toks, token{kind: tokSheetName, text: sb.String()})
		case '#':
			// Error literal (#N/A, #DIV/0!, #VALUE!, #REF!, #NAME?, #NUM!, #NULL!, #CYCLE!)
			start := i
			i++
			for i < n {
				c := s[i]
				if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '/' {
					i++
					continue
				}
				if c == '!' || c == '?' {
					i++
					break
				}
				break
			}
			toks = append(toks, token{kind: tokError, text: strings.ToUpper(s[start:i])})
		default:
			// Number literal (careful: "1:5" is a row range if followed by ':')
			if (ch >= '0' && ch <= '9') || (ch == '.' && i+1 < n && s[i+1] >= '0' && s[i+1] <= '9') {
				start := i
				hasDot := false
				hasExp := false
				for i < n {
					c := s[i]
					if c >= '0' && c <= '9' {
						i++
					} else if c == '.' && !hasDot && !hasExp {
						hasDot = true
						i++
					} else if (c == 'e' || c == 'E') && !hasExp {
						if i+1 < n && ((s[i+1] >= '0' && s[i+1] <= '9') || ((s[i+1] == '+' || s[i+1] == '-') && i+2 < n && s[i+2] >= '0' && s[i+2] <= '9')) {
							hasExp = true
							i++
							if s[i] == '+' || s[i] == '-' {
								i++
							}
						} else {
							break
						}
					} else {
						break
					}
				}
				rawNum := s[start:i]
				// If immediately followed by ':' (or preceded by ':'), allow integer row ref token
				if !hasDot && !hasExp && ((i < n && s[i] == ':') || (len(toks) > 0 && toks[len(toks)-1].kind == tokColon)) {
					toks = append(toks, token{kind: tokIdent, text: rawNum})
					continue
				}
				val, err := strconv.ParseFloat(rawNum, 64)
				if err != nil {
					return nil, "#VALUE!"
				}
				toks = append(toks, token{kind: tokNumber, text: rawNum, num: val})
				continue
			}

			// Identifier, cell ref ($A$1), function name (RANK.EQ, _xlfn.XLOOKUP), or Unicode sheet name
			if isIdentStartByte(s, i) {
				start := i
				for i < n {
					if s[i] < 0x80 {
						c := s[i]
						if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '$' || c == '.' {
							i++
							continue
						}
						break
					}
					// UTF-8 rune (e.g. Chinese sheet name 财务汇总!B2)
					r, size := decodeRuneInString(s[i:])
					if unicode.IsLetter(r) || unicode.IsDigit(r) {
						i += size
						continue
					}
					break
				}
				ident := s[start:i]
				// Check boolean literal (only when NOT followed by '(' or '!' or ':')
				nextNonSpace := i
				for nextNonSpace < n && (s[nextNonSpace] == ' ' || s[nextNonSpace] == '\t') {
					nextNonSpace++
				}
				isFollowedBySpecial := nextNonSpace < n && (s[nextNonSpace] == '(' || s[nextNonSpace] == '!' || s[nextNonSpace] == ':')
				if !isFollowedBySpecial && (strings.EqualFold(ident, "TRUE") || strings.EqualFold(ident, "FALSE")) {
					toks = append(toks, token{kind: tokBool, text: strings.ToUpper(ident)})
				} else {
					toks = append(toks, token{kind: tokIdent, text: ident})
				}
				continue
			}

			return nil, "#VALUE!"
		}
	}
	toks = append(toks, token{kind: tokEOF})
	return toks, ""
}

func isIdentStartByte(s string, i int) bool {
	c := s[i]
	if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || c == '$' {
		return true
	}
	if c >= 0x80 {
		r, _ := decodeRuneInString(s[i:])
		return unicode.IsLetter(r)
	}
	return false
}

func decodeRuneInString(s string) (rune, int) {
	for _, r := range s {
		return r, len(string(r))
	}
	return 0, 1
}

// ---------- AST Nodes & Recursive-Descent Parser ----------

type exprNode interface {
	eval(ctx evalContext) runtimeVal
}

type literalNode struct {
	val Value
}

func (n literalNode) eval(_ evalContext) runtimeVal { return scalarRV(n.val) }

type arrayLiteralNode struct {
	rows [][]exprNode
}

func (n arrayLiteralNode) eval(ctx evalContext) runtimeVal {
	mat := make([][]Value, len(n.rows))
	maxCols := 0
	for i, row := range n.rows {
		if len(row) > maxCols {
			maxCols = len(row)
		}
		mat[i] = make([]Value, len(row))
		for j, el := range row {
			mat[i][j] = el.eval(ctx).toScalar(ctx)
		}
	}
	return runtimeVal{isRange: true, sheetIdx: -1, matrix: mat}
}

type refNode struct {
	sheetName string
	left      string
	right     string // empty for single cell ref
}

func (n refNode) eval(ctx evalContext) runtimeVal {
	targetSheetIdx := ctx.sheetIdx
	if n.sheetName != "" {
		idx := ctx.ev.wb.SheetIndex(n.sheetName)
		if idx < 0 {
			return errRV("#REF!")
		}
		targetSheetIdx = idx
	}
	if targetSheetIdx < 0 || targetSheetIdx >= len(ctx.ev.wb.Sheets) {
		return errRV("#REF!")
	}
	sh := ctx.ev.wb.Sheets[targetSheetIdx]

	if n.right == "" {
		r, c, ok := ParseCellRef(n.left)
		if !ok {
			return errRV("#NAME?")
		}
		return runtimeVal{
			isRange:  true,
			sheetIdx: targetSheetIdx,
			r1:       r,
			c1:       c,
			r2:       r,
			c2:       c,
		}
	}

	maxR, maxC, _ := sh.Bounds()
	r1, c1, r2, c2, ok := ParseRangeRef(n.left+":"+n.right, maxR, maxC)
	if !ok {
		return errRV("#REF!")
	}
	return runtimeVal{
		isRange:  true,
		sheetIdx: targetSheetIdx,
		r1:       r1,
		c1:       c1,
		r2:       r2,
		c2:       c2,
	}
}

type unaryNode struct {
	op   string
	expr exprNode
}

func (n unaryNode) eval(ctx evalContext) runtimeVal {
	v := n.expr.eval(ctx).toScalar(ctx)
	if v.Kind == ValError {
		return scalarRV(v)
	}
	num, errCode := coerceNumber(v)
	if errCode != "" {
		return errRV(errCode)
	}
	switch n.op {
	case "-":
		return scalarRV(NumVal(-num))
	case "+":
		return scalarRV(NumVal(num))
	case "%":
		return scalarRV(NumVal(num / 100.0))
	default:
		return errRV("#VALUE!")
	}
}

type binaryNode struct {
	op          string
	left, right exprNode
}

func (n binaryNode) eval(ctx evalContext) runtimeVal {
	lv := n.left.eval(ctx).toScalar(ctx)
	if lv.Kind == ValError {
		return scalarRV(lv)
	}
	rv := n.right.eval(ctx).toScalar(ctx)
	if rv.Kind == ValError {
		return scalarRV(rv)
	}

	switch n.op {
	case "&":
		return scalarRV(StrVal(coerceString(lv) + coerceString(rv)))
	case "=", "<>", "<", "<=", ">", ">=":
		cmp := compareExcelValues(lv, rv)
		var res bool
		switch n.op {
		case "=":
			res = cmp == 0
		case "<>":
			res = cmp != 0
		case "<":
			res = cmp < 0
		case "<=":
			res = cmp <= 0
		case ">":
			res = cmp > 0
		case ">=":
			res = cmp >= 0
		}
		return scalarRV(BoolVal(res))
	default:
		ln, lerr := coerceNumber(lv)
		if lerr != "" {
			return errRV(lerr)
		}
		rn, rerr := coerceNumber(rv)
		if rerr != "" {
			return errRV(rerr)
		}
		var out float64
		switch n.op {
		case "+":
			out = ln + rn
		case "-":
			out = ln - rn
		case "*":
			out = ln * rn
		case "/":
			if rn == 0 {
				return errRV("#DIV/0!")
			}
			out = ln / rn
		case "^":
			out = math.Pow(ln, rn)
		default:
			return errRV("#VALUE!")
		}
		if math.IsNaN(out) || math.IsInf(out, 0) {
			return errRV("#NUM!")
		}
		return scalarRV(NumVal(out))
	}
}

type funcCallNode struct {
	name string
	args []exprNode // nil entry represents omitted optional argument e.g. IF(A1, 1, )
}

func (n funcCallNode) eval(ctx evalContext) runtimeVal {
	return evalExcelFunction(n.name, n.args, ctx)
}

type formulaParser struct {
	toks []token
	pos  int
	err  string
}

func parseFormulaString(src string) (exprNode, string) {
	toks, lexErr := lexFormula(src)
	if lexErr != "" {
		return nil, lexErr
	}
	p := &formulaParser{toks: toks}
	node := p.parseComparison()
	if p.err != "" {
		return nil, p.err
	}
	if p.peek().kind != tokEOF {
		return nil, "#VALUE!"
	}
	if node == nil {
		return literalNode{val: EmptyVal()}, ""
	}
	return node, ""
}

func (p *formulaParser) peek() token {
	if p.pos >= len(p.toks) {
		return token{kind: tokEOF}
	}
	return p.toks[p.pos]
}

func (p *formulaParser) next() token {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *formulaParser) parseComparison() exprNode {
	left := p.parseConcat()
	for p.err == "" {
		t := p.peek()
		if t.kind == tokOp && (t.text == "=" || t.text == "<>" || t.text == "<" || t.text == "<=" || t.text == ">" || t.text == ">=") {
			p.next()
			right := p.parseConcat()
			left = binaryNode{op: t.text, left: left, right: right}
		} else {
			break
		}
	}
	return left
}

func (p *formulaParser) parseConcat() exprNode {
	left := p.parseAdditive()
	for p.err == "" {
		t := p.peek()
		if t.kind == tokOp && t.text == "&" {
			p.next()
			right := p.parseAdditive()
			left = binaryNode{op: "&", left: left, right: right}
		} else {
			break
		}
	}
	return left
}

func (p *formulaParser) parseAdditive() exprNode {
	left := p.parseMultiplicative()
	for p.err == "" {
		t := p.peek()
		if t.kind == tokOp && (t.text == "+" || t.text == "-") {
			p.next()
			right := p.parseMultiplicative()
			left = binaryNode{op: t.text, left: left, right: right}
		} else {
			break
		}
	}
	return left
}

func (p *formulaParser) parseMultiplicative() exprNode {
	left := p.parsePower()
	for p.err == "" {
		t := p.peek()
		if t.kind == tokOp && (t.text == "*" || t.text == "/") {
			p.next()
			right := p.parsePower()
			left = binaryNode{op: t.text, left: left, right: right}
		} else {
			break
		}
	}
	return left
}

func (p *formulaParser) parsePower() exprNode {
	left := p.parseUnary()
	for p.err == "" {
		t := p.peek()
		if t.kind == tokOp && t.text == "^" {
			p.next()
			right := p.parseUnary()
			left = binaryNode{op: "^", left: left, right: right}
		} else {
			break
		}
	}
	return left
}

func (p *formulaParser) parseUnary() exprNode {
	t := p.peek()
	if t.kind == tokOp && (t.text == "+" || t.text == "-") {
		p.next()
		sub := p.parseUnary()
		return unaryNode{op: t.text, expr: sub}
	}
	node := p.parsePrimary()
	for p.err == "" && p.peek().kind == tokOp && p.peek().text == "%" {
		p.next()
		node = unaryNode{op: "%", expr: node}
	}
	return node
}

func (p *formulaParser) parsePrimary() exprNode {
	if p.err != "" {
		return literalNode{val: ErrVal(p.err)}
	}
	t := p.next()
	switch t.kind {
	case tokNumber:
		return literalNode{val: NumVal(t.num)}
	case tokString:
		return literalNode{val: StrVal(t.text)}
	case tokBool:
		return literalNode{val: BoolVal(t.text == "TRUE")}
	case tokError:
		return literalNode{val: ErrVal(t.text)}
	case tokLParen:
		inner := p.parseComparison()
		if p.peek().kind != tokRParen {
			p.err = "#VALUE!"
			return literalNode{val: ErrVal("#VALUE!")}
		}
		p.next()
		return inner
	case tokLBrace:
		var rows [][]exprNode
		var curRow []exprNode
		for p.err == "" && p.peek().kind != tokRBrace && p.peek().kind != tokEOF {
			curRow = append(curRow, p.parseComparison())
			if p.peek().kind == tokComma {
				p.next()
			} else if p.peek().kind == tokSemi {
				p.next()
				rows = append(rows, curRow)
				curRow = nil
			} else {
				break
			}
		}
		if len(curRow) > 0 {
			rows = append(rows, curRow)
		}
		if p.peek().kind != tokRBrace {
			p.err = "#VALUE!"
			return literalNode{val: ErrVal("#VALUE!")}
		}
		p.next()
		return arrayLiteralNode{rows: rows}
	case tokSheetName:
		if p.peek().kind != tokBang {
			p.err = "#NAME?"
			return literalNode{val: ErrVal("#NAME?")}
		}
		p.next() // consume !
		return p.parseRefAfterSheet(t.text)
	case tokIdent:
		// 1. Unquoted sheet reference: Sheet1!A1
		if p.peek().kind == tokBang {
			p.next()
			return p.parseRefAfterSheet(t.text)
		}
		// 2. Function call: SUM(...)
		if p.peek().kind == tokLParen {
			p.next() // consume (
			var args []exprNode
			if p.peek().kind != tokRParen {
				for p.err == "" {
					if p.peek().kind == tokComma {
						// Omitted argument
						args = append(args, nil)
						p.next()
						if p.peek().kind == tokRParen {
							args = append(args, nil)
							break
						}
						continue
					}
					args = append(args, p.parseComparison())
					if p.peek().kind == tokComma {
						p.next()
						if p.peek().kind == tokRParen {
							args = append(args, nil)
							break
						}
					} else {
						break
					}
				}
			}
			if p.peek().kind != tokRParen {
				p.err = "#VALUE!"
				return literalNode{val: ErrVal("#VALUE!")}
			}
			p.next()
			return funcCallNode{name: normalizeFuncName(t.text), args: args}
		}
		// 3. Range reference: A1:B5 or A:D or 1:5
		if p.peek().kind == tokColon {
			p.next()
			rhs := p.next()
			if rhs.kind != tokIdent {
				p.err = "#REF!"
				return literalNode{val: ErrVal("#REF!")}
			}
			// Optional redundant Sheet1! on RHS (e.g. Sheet1!A1:Sheet1!B5)
			if p.peek().kind == tokBang {
				p.next()
				rhs = p.next()
			}
			return refNode{left: t.text, right: rhs.text}
		}
		// 4. Single cell reference: A1, $B$4
		return refNode{left: t.text}
	default:
		p.err = "#VALUE!"
		return literalNode{val: ErrVal("#VALUE!")}
	}
}

func (p *formulaParser) parseRefAfterSheet(sheetName string) exprNode {
	lhs := p.next()
	if lhs.kind != tokIdent {
		p.err = "#REF!"
		return literalNode{val: ErrVal("#REF!")}
	}
	if p.peek().kind == tokColon {
		p.next()
		// Handle optional repeated sheet qualifier e.g. 'Q1'!A1:'Q1'!B5
		if p.peek().kind == tokSheetName {
			p.next()
			if p.peek().kind == tokBang {
				p.next()
			}
		}
		rhs := p.next()
		if rhs.kind == tokIdent && p.peek().kind == tokBang {
			p.next()
			rhs = p.next()
		}
		if rhs.kind != tokIdent {
			p.err = "#REF!"
			return literalNode{val: ErrVal("#REF!")}
		}
		return refNode{sheetName: sheetName, left: lhs.text, right: rhs.text}
	}
	return refNode{sheetName: sheetName, left: lhs.text}
}

func normalizeFuncName(raw string) string {
	up := strings.ToUpper(strings.TrimSpace(raw))
	up = strings.TrimPrefix(up, "_XLFN._XLWS.")
	up = strings.TrimPrefix(up, "_XLFN.")
	return up
}

// ---------- Excel Type Coercion & Comparison Rules ----------

func coerceNumber(v Value) (float64, string) {
	switch v.Kind {
	case ValEmpty:
		return 0, ""
	case ValNumber:
		return v.Num, ""
	case ValBool:
		if v.Bool {
			return 1, ""
		}
		return 0, ""
	case ValString:
		s := strings.TrimSpace(v.Str)
		if s == "" {
			return 0, "#VALUE!"
		}
		// Strip optional currency/commas/percent when explicitly numeric
		n, ok := parseFlexibleNumber(s)
		if !ok {
			return 0, "#VALUE!"
		}
		return n, ""
	case ValError:
		return 0, v.Str
	default:
		return 0, "#VALUE!"
	}
}

func parseFlexibleNumber(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	isPct := false
	if strings.HasSuffix(s, "%") {
		isPct = true
		s = strings.TrimSpace(strings.TrimSuffix(s, "%"))
	}
	s = strings.TrimPrefix(s, "¥")
	s = strings.TrimPrefix(s, "￥")
	s = strings.TrimPrefix(s, "$")
	s = strings.ReplaceAll(s, ",", "")
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	if isPct {
		n /= 100.0
	}
	return n, true
}

func coerceString(v Value) string {
	return v.RawString()
}

func coerceBool(v Value) (bool, string) {
	switch v.Kind {
	case ValEmpty:
		return false, ""
	case ValBool:
		return v.Bool, ""
	case ValNumber:
		return v.Num != 0, ""
	case ValString:
		if strings.EqualFold(strings.TrimSpace(v.Str), "TRUE") {
			return true, ""
		}
		if strings.EqualFold(strings.TrimSpace(v.Str), "FALSE") {
			return false, ""
		}
		return false, "#VALUE!"
	case ValError:
		return false, v.Str
	default:
		return false, "#VALUE!"
	}
}

// compareExcelValues implements Excel ordering:
// Empty behaves like 0 vs Number, "" vs String, FALSE vs Bool;
// Across distinct types: Number < String < Bool (case-insensitive string equality).
func compareExcelValues(a, b Value) int {
	if a.Kind == ValEmpty && b.Kind == ValEmpty {
		return 0
	}
	if a.Kind == ValEmpty {
		switch b.Kind {
		case ValNumber:
			a = NumVal(0)
		case ValString:
			a = StrVal("")
		case ValBool:
			a = BoolVal(false)
		}
	} else if b.Kind == ValEmpty {
		switch a.Kind {
		case ValNumber:
			b = NumVal(0)
		case ValString:
			b = StrVal("")
		case ValBool:
			b = BoolVal(false)
		}
	}
	if a.Kind != b.Kind {
		rank := func(k ValueKind) int {
			switch k {
			case ValNumber:
				return 1
			case ValString:
				return 2
			case ValBool:
				return 3
			default:
				return 4
			}
		}
		ra, rb := rank(a.Kind), rank(b.Kind)
		if ra < rb {
			return -1
		}
		if ra > rb {
			return 1
		}
		return 0
	}
	switch a.Kind {
	case ValNumber:
		if math.Abs(a.Num-b.Num) <= 1e-12*math.Max(1, math.Max(math.Abs(a.Num), math.Abs(b.Num))) && a.Num == b.Num {
			return 0
		}
		if a.Num < b.Num {
			return -1
		}
		if a.Num > b.Num {
			return 1
		}
		return 0
	case ValString:
		la := strings.ToLower(a.Str)
		lb := strings.ToLower(b.Str)
		if la < lb {
			return -1
		}
		if la > lb {
			return 1
		}
		return 0
	case ValBool:
		if a.Bool == b.Bool {
			return 0
		}
		if !a.Bool && b.Bool {
			return -1
		}
		return 1
	default:
		return 0
	}
}

// ---------- Excel 1900 Date Serial Helpers ----------

var excelEpoch1899 = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)

func timeToExcelSerial(t time.Time) float64 {
	utc := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
	days := utc.Sub(excelEpoch1899).Hours() / 24.0
	if days < 61 {
		// Before 1900-03-01 (Excel's fictional 1900-02-29 is serial 60)
		days -= 1
	}
	return days
}

func excelSerialToTime(serial float64) time.Time {
	if serial < 60 {
		serial += 1
	}
	ns := int64(math.Round(serial * 86400.0 * 1e9))
	return excelEpoch1899.Add(time.Duration(ns))
}

func coerceDateTime(v Value) (time.Time, string) {
	if v.Kind == ValError {
		return time.Time{}, v.Str
	}
	if v.Kind == ValNumber || v.Kind == ValEmpty {
		return excelSerialToTime(v.Num), ""
	}
	if v.Kind == ValString {
		s := strings.TrimSpace(v.Str)
		for _, layout := range []string{
			"2006-01-02",
			"2006/01/02",
			"2006-1-2",
			"2006/1/2",
			"2006-01-02 15:04:05",
			time.RFC3339,
			"01/02/2006",
		} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC(), ""
			}
		}
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			return excelSerialToTime(n), ""
		}
	}
	return time.Time{}, "#VALUE!"
}

// ---------- Criteria Predicate Builder (SUMIF / SUMIFS / COUNTIF / etc.) ----------

func buildCriteriaMatcher(crit Value) func(Value) bool {
	switch crit.Kind {
	case ValEmpty:
		return func(v Value) bool {
			return v.Kind == ValEmpty || (v.Kind == ValString && v.Str == "")
		}
	case ValNumber:
		target := crit.Num
		return func(v Value) bool {
			if v.Kind == ValNumber {
				return v.Num == target
			}
			if v.Kind == ValString {
				if n, err := strconv.ParseFloat(strings.TrimSpace(v.Str), 64); err == nil {
					return n == target
				}
			}
			return false
		}
	case ValBool:
		target := crit.Bool
		return func(v Value) bool {
			return v.Kind == ValBool && v.Bool == target
		}
	case ValError:
		target := crit.Str
		return func(v Value) bool {
			return v.Kind == ValError && strings.EqualFold(v.Str, target)
		}
	case ValString:
		raw := crit.Str
		if raw == "" {
			return func(v Value) bool {
				return v.Kind == ValEmpty || (v.Kind == ValString && v.Str == "")
			}
		}
		op := "="
		rest := raw
		switch {
		case strings.HasPrefix(raw, "<>"):
			op = "<>"
			rest = raw[2:]
		case strings.HasPrefix(raw, "<="):
			op = "<="
			rest = raw[2:]
		case strings.HasPrefix(raw, ">="):
			op = ">="
			rest = raw[2:]
		case strings.HasPrefix(raw, "<"):
			op = "<"
			rest = raw[1:]
		case strings.HasPrefix(raw, ">"):
			op = ">"
			rest = raw[1:]
		case strings.HasPrefix(raw, "="):
			op = "="
			rest = raw[1:]
		}

		// Empty check "=" or "<>"
		if rest == "" && (op == "=" || op == "<>") {
			if op == "=" {
				return func(v Value) bool {
					return v.Kind == ValEmpty || (v.Kind == ValString && v.Str == "")
				}
			}
			return func(v Value) bool {
				return v.Kind != ValEmpty && !(v.Kind == ValString && v.Str == "")
			}
		}

		// Numeric or date comparison
		if numTarget, ok := parseFlexibleNumber(rest); ok {
			return func(v Value) bool {
				var vn float64
				switch v.Kind {
				case ValNumber:
					vn = v.Num
				case ValString:
					if op == "=" || op == "<>" {
						parsed, pok := parseFlexibleNumber(v.Str)
						if !pok {
							return op == "<>"
						}
						vn = parsed
					} else {
						return false
					}
				default:
					if op == "<>" {
						return true
					}
					return false
				}
				switch op {
				case "=":
					return vn == numTarget
				case "<>":
					return vn != numTarget
				case "<":
					return vn < numTarget
				case "<=":
					return vn <= numTarget
				case ">":
					return vn > numTarget
				case ">=":
					return vn >= numTarget
				}
				return false
			}
		}

		// Wildcard check for "=" and "<>" (*, ?, ~*, ~?)
		if (op == "=" || op == "<>") && (strings.Contains(rest, "*") || strings.Contains(rest, "?")) {
			re := compileExcelWildcard(rest)
			return func(v Value) bool {
				if v.Kind == ValError {
					return false
				}
				if v.Kind != ValString {
					return op == "<>"
				}
				matched := re.MatchString(v.Str)
				if op == "=" {
					return matched
				}
				return !matched
			}
		}

		// Boolean or text comparison
		if strings.EqualFold(rest, "TRUE") || strings.EqualFold(rest, "FALSE") {
			bTarget := strings.EqualFold(rest, "TRUE")
			return func(v Value) bool {
				if v.Kind == ValBool {
					if op == "=" {
						return v.Bool == bTarget
					}
					if op == "<>" {
						return v.Bool != bTarget
					}
				}
				if v.Kind == ValString {
					eq := strings.EqualFold(v.Str, rest)
					if op == "=" {
						return eq
					}
					if op == "<>" {
						return !eq
					}
				}
				return op == "<>"
			}
		}

		targetVal := StrVal(rest)
		return func(v Value) bool {
			if v.Kind == ValError {
				return false
			}
			if v.Kind != ValString {
				if v.Kind == ValEmpty && rest == "" {
					return op == "="
				}
				return op == "<>"
			}
			cmp := compareExcelValues(v, targetVal)
			switch op {
			case "=":
				return cmp == 0
			case "<>":
				return cmp != 0
			case "<":
				return cmp < 0
			case "<=":
				return cmp <= 0
			case ">":
				return cmp > 0
			case ">=":
				return cmp >= 0
			}
			return false
		}
	}
	return func(Value) bool { return false }
}

func compileExcelWildcard(pattern string) *regexp.Regexp {
	var sb strings.Builder
	sb.WriteString("(?is)^")
	runes := []rune(pattern)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '~' && i+1 < len(runes) {
			sb.WriteString(regexp.QuoteMeta(string(runes[i+1])))
			i++
			continue
		}
		if r == '*' {
			sb.WriteString(".*")
		} else if r == '?' {
			sb.WriteString(".")
		} else {
			sb.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	sb.WriteString("$")
	re, err := regexp.Compile(sb.String())
	if err != nil {
		return regexp.MustCompile("^$")
	}
	return re
}

// ---------- 85+ Excel Built-in Function Dispatcher ----------

func evalArgScalar(args []exprNode, idx int, ctx evalContext) (Value, bool) {
	if idx < 0 || idx >= len(args) || args[idx] == nil {
		return EmptyVal(), false
	}
	return args[idx].eval(ctx).toScalar(ctx), true
}

func evalArgRaw(args []exprNode, idx int, ctx evalContext) (runtimeVal, bool) {
	if idx < 0 || idx >= len(args) || args[idx] == nil {
		return scalarRV(EmptyVal()), false
	}
	return args[idx].eval(ctx), true
}

// collectNumbersFromArgs gathers numeric values following Excel aggregate rules:
// - inside ranges/arrays: only ValNumber cells are included (strings & booleans ignored; errors propagate!)
// - direct scalar arguments: coerced via coerceNumber.
func collectNumbersFromArgs(args []exprNode, ctx evalContext) ([]float64, string) {
	var nums []float64
	for _, arg := range args {
		if arg == nil {
			nums = append(nums, 0)
			continue
		}
		rv := arg.eval(ctx)
		if !rv.isRange {
			if rv.scalar.Kind == ValError {
				return nil, rv.scalar.Str
			}
			n, errCode := coerceNumber(rv.scalar)
			if errCode != "" {
				return nil, errCode
			}
			nums = append(nums, n)
			continue
		}
		var firstErr string
		rv.forEachCell(ctx, false, func(v Value) bool {
			if v.Kind == ValError {
				firstErr = v.Str
				return false
			}
			if v.Kind == ValNumber {
				nums = append(nums, v.Num)
			}
			return true
		})
		if firstErr != "" {
			return nil, firstErr
		}
	}
	return nums, ""
}

func evalExcelFunction(name string, args []exprNode, ctx evalContext) runtimeVal {
	switch name {

	// ==================== 1. Logical & Error Handling ====================
	case "TRUE":
		return scalarRV(BoolVal(true))
	case "FALSE":
		return scalarRV(BoolVal(false))
	case "NA":
		return errRV("#N/A")

	case "IF":
		if len(args) < 2 || len(args) > 3 {
			return errRV("#VALUE!")
		}
		condVal, _ := evalArgScalar(args, 0, ctx)
		if condVal.Kind == ValError {
			return scalarRV(condVal)
		}
		b, errCode := coerceBool(condVal)
		if errCode != "" {
			return errRV(errCode)
		}
		if b {
			if args[1] == nil {
				return scalarRV(NumVal(0))
			}
			return args[1].eval(ctx)
		}
		if len(args) < 3 {
			return scalarRV(BoolVal(false))
		}
		if args[2] == nil {
			return scalarRV(NumVal(0))
		}
		return args[2].eval(ctx)

	case "IFS":
		if len(args) < 2 || len(args)%2 != 0 {
			return errRV("#VALUE!")
		}
		for i := 0; i < len(args); i += 2 {
			cv, _ := evalArgScalar(args, i, ctx)
			if cv.Kind == ValError {
				return scalarRV(cv)
			}
			b, errCode := coerceBool(cv)
			if errCode != "" {
				return errRV(errCode)
			}
			if b {
				if args[i+1] == nil {
					return scalarRV(EmptyVal())
				}
				return args[i+1].eval(ctx)
			}
		}
		return errRV("#N/A")

	case "SWITCH":
		if len(args) < 3 {
			return errRV("#VALUE!")
		}
		expr, _ := evalArgScalar(args, 0, ctx)
		if expr.Kind == ValError {
			return scalarRV(expr)
		}
		i := 1
		for i+1 < len(args) {
			mv, _ := evalArgScalar(args, i, ctx)
			if mv.Kind == ValError {
				return scalarRV(mv)
			}
			if compareExcelValues(expr, mv) == 0 {
				if args[i+1] == nil {
					return scalarRV(EmptyVal())
				}
				return args[i+1].eval(ctx)
			}
			i += 2
		}
		if i < len(args) {
			if args[i] == nil {
				return scalarRV(EmptyVal())
			}
			return args[i].eval(ctx)
		}
		return errRV("#N/A")

	case "CHOOSE":
		if len(args) < 2 {
			return errRV("#VALUE!")
		}
		iv, _ := evalArgScalar(args, 0, ctx)
		if iv.Kind == ValError {
			return scalarRV(iv)
		}
		idxF, errCode := coerceNumber(iv)
		if errCode != "" {
			return errRV(errCode)
		}
		idx := int(math.Trunc(idxF))
		if idx < 1 || idx >= len(args) {
			return errRV("#VALUE!")
		}
		if args[idx] == nil {
			return scalarRV(NumVal(0))
		}
		return args[idx].eval(ctx)

	case "AND", "OR", "XOR":
		if len(args) == 0 {
			return errRV("#VALUE!")
		}
		var bools []bool
		for _, arg := range args {
			if arg == nil {
				continue
			}
			rv := arg.eval(ctx)
			if !rv.isRange {
				if rv.scalar.Kind == ValError {
					return scalarRV(rv.scalar)
				}
				if rv.scalar.Kind == ValEmpty {
					continue
				}
				b, errCode := coerceBool(rv.scalar)
				if errCode != "" {
					return errRV(errCode)
				}
				bools = append(bools, b)
				continue
			}
			var firstErr string
			rv.forEachCell(ctx, false, func(v Value) bool {
				if v.Kind == ValError {
					firstErr = v.Str
					return false
				}
				if v.Kind == ValBool {
					bools = append(bools, v.Bool)
				} else if v.Kind == ValNumber {
					bools = append(bools, v.Num != 0)
				}
				return true
			})
			if firstErr != "" {
				return errRV(firstErr)
			}
		}
		if len(bools) == 0 {
			return errRV("#VALUE!")
		}
		switch name {
		case "AND":
			for _, b := range bools {
				if !b {
					return scalarRV(BoolVal(false))
				}
			}
			return scalarRV(BoolVal(true))
		case "OR":
			for _, b := range bools {
				if b {
					return scalarRV(BoolVal(true))
				}
			}
			return scalarRV(BoolVal(false))
		default: // XOR
			trueCount := 0
			for _, b := range bools {
				if b {
					trueCount++
				}
			}
			return scalarRV(BoolVal(trueCount%2 == 1))
		}

	case "NOT":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		v, _ := evalArgScalar(args, 0, ctx)
		if v.Kind == ValError {
			return scalarRV(v)
		}
		b, errCode := coerceBool(v)
		if errCode != "" {
			return errRV(errCode)
		}
		return scalarRV(BoolVal(!b))

	case "IFERROR":
		if len(args) != 2 {
			return errRV("#VALUE!")
		}
		rv, _ := evalArgRaw(args, 0, ctx)
		sc := rv.toScalar(ctx)
		if sc.Kind == ValError && sc.Str != "#CYCLE!" {
			if args[1] == nil {
				return scalarRV(NumVal(0))
			}
			return args[1].eval(ctx)
		}
		return scalarRV(sc)

	case "IFNA":
		if len(args) != 2 {
			return errRV("#VALUE!")
		}
		rv, _ := evalArgRaw(args, 0, ctx)
		sc := rv.toScalar(ctx)
		if sc.Kind == ValError && sc.Str == "#N/A" {
			if args[1] == nil {
				return scalarRV(NumVal(0))
			}
			return args[1].eval(ctx)
		}
		return scalarRV(sc)

	case "ISBLANK":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		v, _ := evalArgScalar(args, 0, ctx)
		return scalarRV(BoolVal(v.Kind == ValEmpty))

	case "ISNUMBER":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		v, _ := evalArgScalar(args, 0, ctx)
		return scalarRV(BoolVal(v.Kind == ValNumber))

	case "ISTEXT":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		v, _ := evalArgScalar(args, 0, ctx)
		return scalarRV(BoolVal(v.Kind == ValString))

	case "ISLOGICAL":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		v, _ := evalArgScalar(args, 0, ctx)
		return scalarRV(BoolVal(v.Kind == ValBool))

	case "ISERROR":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		v, _ := evalArgScalar(args, 0, ctx)
		return scalarRV(BoolVal(v.Kind == ValError))

	case "ISNA":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		v, _ := evalArgScalar(args, 0, ctx)
		return scalarRV(BoolVal(v.Kind == ValError && v.Str == "#N/A"))

	// ==================== 2. Aggregates & Statistics ====================
	case "SUM":
		nums, errCode := collectNumbersFromArgs(args, ctx)
		if errCode != "" {
			return errRV(errCode)
		}
		sum := 0.0
		for _, n := range nums {
			sum += n
		}
		return scalarRV(NumVal(sum))

	case "AVERAGE":
		if len(args) == 0 {
			return errRV("#VALUE!")
		}
		nums, errCode := collectNumbersFromArgs(args, ctx)
		if errCode != "" {
			return errRV(errCode)
		}
		if len(nums) == 0 {
			return errRV("#DIV/0!")
		}
		sum := 0.0
		for _, n := range nums {
			sum += n
		}
		return scalarRV(NumVal(sum / float64(len(nums))))

	case "MEDIAN":
		if len(args) == 0 {
			return errRV("#VALUE!")
		}
		nums, errCode := collectNumbersFromArgs(args, ctx)
		if errCode != "" {
			return errRV(errCode)
		}
		if len(nums) == 0 {
			return errRV("#NUM!")
		}
		sort.Float64s(nums)
		mid := len(nums) / 2
		if len(nums)%2 == 1 {
			return scalarRV(NumVal(nums[mid]))
		}
		return scalarRV(NumVal((nums[mid-1] + nums[mid]) / 2.0))

	case "MIN":
		nums, errCode := collectNumbersFromArgs(args, ctx)
		if errCode != "" {
			return errRV(errCode)
		}
		if len(nums) == 0 {
			return scalarRV(NumVal(0))
		}
		m := nums[0]
		for _, n := range nums[1:] {
			if n < m {
				m = n
			}
		}
		return scalarRV(NumVal(m))

	case "MAX":
		nums, errCode := collectNumbersFromArgs(args, ctx)
		if errCode != "" {
			return errRV(errCode)
		}
		if len(nums) == 0 {
			return scalarRV(NumVal(0))
		}
		m := nums[0]
		for _, n := range nums[1:] {
			if n > m {
				m = n
			}
		}
		return scalarRV(NumVal(m))

	case "PRODUCT":
		nums, errCode := collectNumbersFromArgs(args, ctx)
		if errCode != "" {
			return errRV(errCode)
		}
		if len(nums) == 0 {
			return scalarRV(NumVal(0))
		}
		prod := 1.0
		for _, n := range nums {
			prod *= n
		}
		return scalarRV(NumVal(prod))

	case "COUNT":
		cnt := 0
		for _, arg := range args {
			if arg == nil {
				continue
			}
			rv := arg.eval(ctx)
			if !rv.isRange {
				if rv.scalar.Kind == ValNumber {
					cnt++
				} else if rv.scalar.Kind == ValString {
					if _, ok := parseFlexibleNumber(rv.scalar.Str); ok {
						cnt++
					}
				}
				continue
			}
			rv.forEachCell(ctx, false, func(v Value) bool {
				if v.Kind == ValNumber {
					cnt++
				}
				return true
			})
		}
		return scalarRV(NumVal(float64(cnt)))

	case "COUNTA":
		cnt := 0
		for _, arg := range args {
			if arg == nil {
				cnt++
				continue
			}
			rv := arg.eval(ctx)
			if !rv.isRange {
				if rv.scalar.Kind != ValEmpty {
					cnt++
				}
				continue
			}
			rv.forEachCell(ctx, false, func(v Value) bool {
				if v.Kind != ValEmpty {
					cnt++
				}
				return true
			})
		}
		return scalarRV(NumVal(float64(cnt)))

	case "COUNTBLANK":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		rv, _ := evalArgRaw(args, 0, ctx)
		cnt := 0
		rv.forEachCell(ctx, true, func(v Value) bool {
			if v.Kind == ValEmpty || (v.Kind == ValString && v.Str == "") {
				cnt++
			}
			return true
		})
		return scalarRV(NumVal(float64(cnt)))

	case "SUMPRODUCT":
		if len(args) == 0 {
			return errRV("#VALUE!")
		}
		ranges := make([]runtimeVal, len(args))
		var rows, cols int
		for i, arg := range args {
			if arg == nil {
				return errRV("#VALUE!")
			}
			ranges[i] = arg.eval(ctx)
			r, c := ranges[i].dims()
			if i == 0 {
				rows, cols = r, c
			} else if r != rows || c != cols {
				return errRV("#VALUE!")
			}
		}
		total := 0.0
		for r := 0; r < rows; r++ {
			for c := 0; c < cols; c++ {
				prod := 1.0
				for _, rng := range ranges {
					v := rng.at(ctx, r, c)
					if v.Kind == ValError {
						return scalarRV(v)
					}
					if v.Kind == ValNumber {
						prod *= v.Num
					} else {
						prod = 0
					}
				}
				total += prod
			}
		}
		return scalarRV(NumVal(total))

	case "LARGE", "SMALL":
		if len(args) != 2 {
			return errRV("#VALUE!")
		}
		nums, errCode := collectNumbersFromArgs(args[:1], ctx)
		if errCode != "" {
			return errRV(errCode)
		}
		kv, _ := evalArgScalar(args, 1, ctx)
		if kv.Kind == ValError {
			return scalarRV(kv)
		}
		kf, kerr := coerceNumber(kv)
		if kerr != "" {
			return errRV(kerr)
		}
		k := int(math.Trunc(kf))
		if k < 1 || k > len(nums) {
			return errRV("#NUM!")
		}
		sort.Float64s(nums)
		if name == "SMALL" {
			return scalarRV(NumVal(nums[k-1]))
		}
		return scalarRV(NumVal(nums[len(nums)-k]))

	case "RANK", "RANK.EQ":
		if len(args) < 2 || len(args) > 3 {
			return errRV("#VALUE!")
		}
		nv, _ := evalArgScalar(args, 0, ctx)
		if nv.Kind == ValError {
			return scalarRV(nv)
		}
		target, nerr := coerceNumber(nv)
		if nerr != "" {
			return errRV(nerr)
		}
		nums, errCode := collectNumbersFromArgs(args[1:2], ctx)
		if errCode != "" {
			return errRV(errCode)
		}
		asc := false
		if len(args) == 3 && args[2] != nil {
			ov, _ := evalArgScalar(args, 2, ctx)
			if ov.Kind == ValError {
				return scalarRV(ov)
			}
			on, oerr := coerceNumber(ov)
			if oerr != "" {
				return errRV(oerr)
			}
			asc = on != 0
		}
		found := false
		better := 0
		for _, x := range nums {
			if x == target {
				found = true
			} else if (!asc && x > target) || (asc && x < target) {
				better++
			}
		}
		if !found {
			return errRV("#N/A")
		}
		return scalarRV(NumVal(float64(better + 1)))

	case "STDEV", "STDEV.S", "STDEV.P", "VAR", "VAR.S", "VAR.P":
		nums, errCode := collectNumbersFromArgs(args, ctx)
		if errCode != "" {
			return errRV(errCode)
		}
		isPop := strings.HasSuffix(name, ".P")
		minN := 2
		if isPop {
			minN = 1
		}
		if len(nums) < minN {
			return errRV("#DIV/0!")
		}
		mean := 0.0
		for _, x := range nums {
			mean += x
		}
		mean /= float64(len(nums))
		sq := 0.0
		for _, x := range nums {
			d := x - mean
			sq += d * d
		}
		denom := float64(len(nums) - 1)
		if isPop {
			denom = float64(len(nums))
		}
		variance := sq / denom
		if strings.HasPrefix(name, "VAR") {
			return scalarRV(NumVal(variance))
		}
		return scalarRV(NumVal(math.Sqrt(variance)))

	// ==================== 3. Math & Rounding ====================
	case "PI":
		return scalarRV(NumVal(math.Pi))

	case "ABS", "SQRT", "EXP", "LN", "LOG10", "INT", "SIGN":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		v, _ := evalArgScalar(args, 0, ctx)
		if v.Kind == ValError {
			return scalarRV(v)
		}
		n, errCode := coerceNumber(v)
		if errCode != "" {
			return errRV(errCode)
		}
		switch name {
		case "ABS":
			return scalarRV(NumVal(math.Abs(n)))
		case "SQRT":
			if n < 0 {
				return errRV("#NUM!")
			}
			return scalarRV(NumVal(math.Sqrt(n)))
		case "EXP":
			return scalarRV(NumVal(math.Exp(n)))
		case "LN":
			if n <= 0 {
				return errRV("#NUM!")
			}
			return scalarRV(NumVal(math.Log(n)))
		case "LOG10":
			if n <= 0 {
				return errRV("#NUM!")
			}
			return scalarRV(NumVal(math.Log10(n)))
		case "INT":
			return scalarRV(NumVal(math.Floor(n)))
		case "SIGN":
			if n > 0 {
				return scalarRV(NumVal(1))
			} else if n < 0 {
				return scalarRV(NumVal(-1))
			}
			return scalarRV(NumVal(0))
		}

	case "LOG":
		if len(args) < 1 || len(args) > 2 {
			return errRV("#VALUE!")
		}
		v, _ := evalArgScalar(args, 0, ctx)
		if v.Kind == ValError {
			return scalarRV(v)
		}
		n, errCode := coerceNumber(v)
		if errCode != "" {
			return errRV(errCode)
		}
		if n <= 0 {
			return errRV("#NUM!")
		}
		base := 10.0
		if len(args) == 2 && args[1] != nil {
			bv, _ := evalArgScalar(args, 1, ctx)
			if bv.Kind == ValError {
				return scalarRV(bv)
			}
			b, berr := coerceNumber(bv)
			if berr != "" {
				return errRV(berr)
			}
			base = b
		}
		if base <= 0 || base == 1 {
			return errRV("#NUM!")
		}
		return scalarRV(NumVal(math.Log(n) / math.Log(base)))

	case "POWER":
		if len(args) != 2 {
			return errRV("#VALUE!")
		}
		av, _ := evalArgScalar(args, 0, ctx)
		if av.Kind == ValError {
			return scalarRV(av)
		}
		bv, _ := evalArgScalar(args, 1, ctx)
		if bv.Kind == ValError {
			return scalarRV(bv)
		}
		a, aerr := coerceNumber(av)
		if aerr != "" {
			return errRV(aerr)
		}
		b, berr := coerceNumber(bv)
		if berr != "" {
			return errRV(berr)
		}
		res := math.Pow(a, b)
		if math.IsNaN(res) || math.IsInf(res, 0) {
			return errRV("#NUM!")
		}
		return scalarRV(NumVal(res))

	case "MOD":
		if len(args) != 2 {
			return errRV("#VALUE!")
		}
		av, _ := evalArgScalar(args, 0, ctx)
		if av.Kind == ValError {
			return scalarRV(av)
		}
		bv, _ := evalArgScalar(args, 1, ctx)
		if bv.Kind == ValError {
			return scalarRV(bv)
		}
		n, aerr := coerceNumber(av)
		if aerr != "" {
			return errRV(aerr)
		}
		d, berr := coerceNumber(bv)
		if berr != "" {
			return errRV(berr)
		}
		if d == 0 {
			return errRV("#DIV/0!")
		}
		// Excel MOD(n, d) = n - d * INT(n / d)
		return scalarRV(NumVal(n - d*math.Floor(n/d)))

	case "ROUND", "ROUNDUP", "ROUNDDOWN", "TRUNC":
		if len(args) < 1 || len(args) > 2 {
			return errRV("#VALUE!")
		}
		if name != "TRUNC" && len(args) != 2 {
			return errRV("#VALUE!")
		}
		nv, _ := evalArgScalar(args, 0, ctx)
		if nv.Kind == ValError {
			return scalarRV(nv)
		}
		n, nerr := coerceNumber(nv)
		if nerr != "" {
			return errRV(nerr)
		}
		digits := 0
		if len(args) == 2 && args[1] != nil {
			dv, _ := evalArgScalar(args, 1, ctx)
			if dv.Kind == ValError {
				return scalarRV(dv)
			}
			df, derr := coerceNumber(dv)
			if derr != "" {
				return errRV(derr)
			}
			digits = int(math.Trunc(df))
		}
		factor := math.Pow(10, float64(digits))
		if math.IsInf(factor, 0) || factor == 0 {
			return scalarRV(NumVal(n))
		}
		scaled := n * factor
		// Guard binary floating-point representation jitter like 1.005 * 100 = 100.49999999999999
		sign := 1.0
		if scaled < 0 {
			sign = -1.0
		}
		absScaled := math.Abs(scaled)
		var out float64
		switch name {
		case "ROUND":
			out = sign * math.Floor(absScaled+0.5+1e-12) / factor
		case "ROUNDUP":
			out = sign * math.Ceil(absScaled-1e-12) / factor
		default: // ROUNDDOWN, TRUNC
			out = sign * math.Floor(absScaled+1e-12) / factor
		}
		return scalarRV(NumVal(out))

	case "CEILING", "FLOOR":
		if len(args) < 1 || len(args) > 2 {
			return errRV("#VALUE!")
		}
		nv, _ := evalArgScalar(args, 0, ctx)
		if nv.Kind == ValError {
			return scalarRV(nv)
		}
		n, nerr := coerceNumber(nv)
		if nerr != "" {
			return errRV(nerr)
		}
		sig := 1.0
		if n < 0 {
			sig = -1.0
		}
		if len(args) == 2 && args[1] != nil {
			sv, _ := evalArgScalar(args, 1, ctx)
			if sv.Kind == ValError {
				return scalarRV(sv)
			}
			s, serr := coerceNumber(sv)
			if serr != "" {
				return errRV(serr)
			}
			sig = s
		}
		if sig == 0 {
			return scalarRV(NumVal(0))
		}
		if name == "CEILING" {
			return scalarRV(NumVal(math.Ceil(n/sig) * sig))
		}
		return scalarRV(NumVal(math.Floor(n/sig) * sig))

	// ==================== 4. Lookup & Reference ====================
	case "ROW", "COLUMN":
		if len(args) == 0 {
			if name == "ROW" {
				return scalarRV(NumVal(float64(ctx.row + 1)))
			}
			return scalarRV(NumVal(float64(ctx.col + 1)))
		}
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		rv, _ := evalArgRaw(args, 0, ctx)
		if code, isErr := rv.isError(); isErr {
			return errRV(code)
		}
		if !rv.isRange || rv.sheetIdx < 0 {
			return errRV("#VALUE!")
		}
		if name == "ROW" {
			return scalarRV(NumVal(float64(rv.r1 + 1)))
		}
		return scalarRV(NumVal(float64(rv.c1 + 1)))

	case "ROWS", "COLUMNS":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		rv, _ := evalArgRaw(args, 0, ctx)
		if code, isErr := rv.isError(); isErr {
			return errRV(code)
		}
		r, c := rv.dims()
		if name == "ROWS" {
			return scalarRV(NumVal(float64(r)))
		}
		return scalarRV(NumVal(float64(c)))

	case "INDIRECT":
		if len(args) < 1 || len(args) > 2 {
			return errRV("#VALUE!")
		}
		sv, _ := evalArgScalar(args, 0, ctx)
		if sv.Kind == ValError {
			return scalarRV(sv)
		}
		refText := strings.TrimSpace(coerceString(sv))
		if refText == "" {
			return errRV("#REF!")
		}
		shName, local := SplitSheetQualifier(refText)
		parts := strings.Split(local, ":")
		var rn refNode
		rn.sheetName = shName
		rn.left = strings.TrimSpace(parts[0])
		if len(parts) == 2 {
			rn.right = strings.TrimSpace(parts[1])
		} else if len(parts) > 2 {
			return errRV("#REF!")
		}
		out := rn.eval(ctx)
		if code, isErr := out.isError(); isErr {
			if code == "#NAME?" {
				return errRV("#REF!")
			}
		}
		return out

	case "INDEX":
		if len(args) < 2 || len(args) > 3 {
			return errRV("#VALUE!")
		}
		arr, _ := evalArgRaw(args, 0, ctx)
		if code, isErr := arr.isError(); isErr {
			return errRV(code)
		}
		rv, _ := evalArgScalar(args, 1, ctx)
		if rv.Kind == ValError {
			return scalarRV(rv)
		}
		rf, rerr := coerceNumber(rv)
		if rerr != "" {
			return errRV(rerr)
		}
		rowNum := int(math.Trunc(rf))
		colNum := 1
		rows, cols := arr.dims()
		if len(args) == 3 && args[2] != nil {
			cv, _ := evalArgScalar(args, 2, ctx)
			if cv.Kind == ValError {
				return scalarRV(cv)
			}
			cf, cerr := coerceNumber(cv)
			if cerr != "" {
				return errRV(cerr)
			}
			colNum = int(math.Trunc(cf))
		} else if rows == 1 && cols > 1 {
			// Single-row vector INDEX(A1:E1, 3) indexes column 3
			colNum = rowNum
			rowNum = 1
		}
		if rowNum == 0 {
			rowNum = 1
		}
		if colNum == 0 {
			colNum = 1
		}
		if rowNum < 1 || rowNum > rows || colNum < 1 || colNum > cols {
			return errRV("#REF!")
		}
		return scalarRV(arr.at(ctx, rowNum-1, colNum-1))

	case "MATCH":
		if len(args) < 2 || len(args) > 3 {
			return errRV("#VALUE!")
		}
		needle, _ := evalArgScalar(args, 0, ctx)
		if needle.Kind == ValError {
			return scalarRV(needle)
		}
		arr, _ := evalArgRaw(args, 1, ctx)
		if code, isErr := arr.isError(); isErr {
			return errRV(code)
		}
		rows, cols := arr.dims()
		if rows != 1 && cols != 1 {
			return errRV("#N/A")
		}
		matchType := 1
		if len(args) == 3 && args[2] != nil {
			mv, _ := evalArgScalar(args, 2, ctx)
			if mv.Kind == ValError {
				return scalarRV(mv)
			}
			mf, merr := coerceNumber(mv)
			if merr != "" {
				return errRV(merr)
			}
			matchType = int(math.Trunc(mf))
		}
		length := rows
		isRowVec := false
		if rows == 1 && cols > 1 {
			length = cols
			isRowVec = true
		}
		idx := matchInVector(ctx, needle, arr, length, isRowVec, matchType)
		if idx < 0 {
			return errRV("#N/A")
		}
		return scalarRV(NumVal(float64(idx + 1)))

	case "VLOOKUP":
		if len(args) < 3 || len(args) > 4 {
			return errRV("#VALUE!")
		}
		needle, _ := evalArgScalar(args, 0, ctx)
		if needle.Kind == ValError {
			return scalarRV(needle)
		}
		tbl, _ := evalArgRaw(args, 1, ctx)
		if code, isErr := tbl.isError(); isErr {
			return errRV(code)
		}
		cv, _ := evalArgScalar(args, 2, ctx)
		if cv.Kind == ValError {
			return scalarRV(cv)
		}
		cf, cerr := coerceNumber(cv)
		if cerr != "" {
			return errRV(cerr)
		}
		colIdx := int(math.Trunc(cf))
		rows, cols := tbl.dims()
		if colIdx < 1 {
			return errRV("#VALUE!")
		}
		if colIdx > cols {
			return errRV("#REF!")
		}
		approx := true
		if len(args) == 4 && args[3] != nil {
			av, _ := evalArgScalar(args, 3, ctx)
			if av.Kind == ValError {
				return scalarRV(av)
			}
			b, berr := coerceBool(av)
			if berr != "" {
				return errRV(berr)
			}
			approx = b
		}
		mType := 0
		if approx {
			mType = 1
		}
		hitRow := matchInTableColOrRow(ctx, needle, tbl, rows, false, mType)
		if hitRow < 0 {
			return errRV("#N/A")
		}
		return scalarRV(tbl.at(ctx, hitRow, colIdx-1))

	case "HLOOKUP":
		if len(args) < 3 || len(args) > 4 {
			return errRV("#VALUE!")
		}
		needle, _ := evalArgScalar(args, 0, ctx)
		if needle.Kind == ValError {
			return scalarRV(needle)
		}
		tbl, _ := evalArgRaw(args, 1, ctx)
		if code, isErr := tbl.isError(); isErr {
			return errRV(code)
		}
		rv, _ := evalArgScalar(args, 2, ctx)
		if rv.Kind == ValError {
			return scalarRV(rv)
		}
		rf, rerr := coerceNumber(rv)
		if rerr != "" {
			return errRV(rerr)
		}
		rowIdx := int(math.Trunc(rf))
		rows, cols := tbl.dims()
		if rowIdx < 1 {
			return errRV("#VALUE!")
		}
		if rowIdx > rows {
			return errRV("#REF!")
		}
		approx := true
		if len(args) == 4 && args[3] != nil {
			av, _ := evalArgScalar(args, 3, ctx)
			if av.Kind == ValError {
				return scalarRV(av)
			}
			b, berr := coerceBool(av)
			if berr != "" {
				return errRV(berr)
			}
			approx = b
		}
		mType := 0
		if approx {
			mType = 1
		}
		hitCol := matchInTableColOrRow(ctx, needle, tbl, cols, true, mType)
		if hitCol < 0 {
			return errRV("#N/A")
		}
		return scalarRV(tbl.at(ctx, rowIdx-1, hitCol))

	case "XLOOKUP":
		// XLOOKUP(lookup_value, lookup_array, return_array, [if_not_found], [match_mode], [search_mode])
		if len(args) < 3 || len(args) > 6 {
			return errRV("#VALUE!")
		}
		needle, _ := evalArgScalar(args, 0, ctx)
		if needle.Kind == ValError {
			return scalarRV(needle)
		}
		lookArr, _ := evalArgRaw(args, 1, ctx)
		if code, isErr := lookArr.isError(); isErr {
			return errRV(code)
		}
		retArr, _ := evalArgRaw(args, 2, ctx)
		if code, isErr := retArr.isError(); isErr {
			return errRV(code)
		}
		lr, lc := lookArr.dims()
		rr, rc := retArr.dims()
		isHorizontal := false
		length := lr
		if lr == 1 && lc >= 1 && lc == rc {
			isHorizontal = true
			length = lc
		} else if lc == 1 && lr == rr {
			isHorizontal = false
			length = lr
		} else {
			return errRV("#VALUE!")
		}

		matchMode := 0
		if len(args) >= 5 && args[4] != nil {
			mv, _ := evalArgScalar(args, 4, ctx)
			if mv.Kind == ValError {
				return scalarRV(mv)
			}
			mf, merr := coerceNumber(mv)
			if merr != "" {
				return errRV(merr)
			}
			matchMode = int(math.Trunc(mf))
		}
		searchMode := 1
		if len(args) >= 6 && args[5] != nil {
			sv, _ := evalArgScalar(args, 5, ctx)
			if sv.Kind == ValError {
				return scalarRV(sv)
			}
			sf, serr := coerceNumber(sv)
			if serr != "" {
				return errRV(serr)
			}
			searchMode = int(math.Trunc(sf))
		}

		hit := xlookupIndex(ctx, needle, lookArr, length, isHorizontal, matchMode, searchMode)
		if hit < 0 {
			if len(args) >= 4 && args[3] != nil {
				return args[3].eval(ctx)
			}
			return errRV("#N/A")
		}
		if isHorizontal {
			return scalarRV(retArr.at(ctx, 0, hit))
		}
		return scalarRV(retArr.at(ctx, hit, 0))

	// ==================== 5. Conditional Aggregates (*IF / *IFS) ====================
	case "COUNTIF":
		if len(args) != 2 {
			return errRV("#VALUE!")
		}
		rng, _ := evalArgRaw(args, 0, ctx)
		if code, isErr := rng.isError(); isErr {
			return errRV(code)
		}
		crit, _ := evalArgScalar(args, 1, ctx)
		matcher := buildCriteriaMatcher(crit)
		rows, cols := rng.dims()
		cnt := 0
		for r := 0; r < rows; r++ {
			for c := 0; c < cols; c++ {
				if matcher(rng.at(ctx, r, c)) {
					cnt++
				}
			}
		}
		return scalarRV(NumVal(float64(cnt)))

	case "COUNTIFS":
		if len(args) < 2 || len(args)%2 != 0 {
			return errRV("#VALUE!")
		}
		return evalMultiCriteriaAgg("COUNTIFS", runtimeVal{}, args, ctx)

	case "SUMIF", "AVERAGEIF":
		if len(args) < 2 || len(args) > 3 {
			return errRV("#VALUE!")
		}
		critRng, _ := evalArgRaw(args, 0, ctx)
		if code, isErr := critRng.isError(); isErr {
			return errRV(code)
		}
		crit, _ := evalArgScalar(args, 1, ctx)
		valRng := critRng
		if len(args) == 3 && args[2] != nil {
			valRng, _ = evalArgRaw(args, 2, ctx)
			if code, isErr := valRng.isError(); isErr {
				return errRV(code)
			}
		}
		matcher := buildCriteriaMatcher(crit)
		rows, cols := critRng.dims()
		sum := 0.0
		cnt := 0
		for r := 0; r < rows; r++ {
			for c := 0; c < cols; c++ {
				if matcher(critRng.at(ctx, r, c)) {
					tv := valRng.at(ctx, r, c)
					if tv.Kind == ValError {
						return scalarRV(tv)
					}
					if tv.Kind == ValNumber {
						sum += tv.Num
						cnt++
					}
				}
			}
		}
		if name == "AVERAGEIF" {
			if cnt == 0 {
				return errRV("#DIV/0!")
			}
			return scalarRV(NumVal(sum / float64(cnt)))
		}
		return scalarRV(NumVal(sum))

	case "SUMIFS", "AVERAGEIFS", "MINIFS", "MAXIFS":
		if len(args) < 3 || (len(args)-1)%2 != 0 {
			return errRV("#VALUE!")
		}
		targetRng, _ := evalArgRaw(args, 0, ctx)
		if code, isErr := targetRng.isError(); isErr {
			return errRV(code)
		}
		return evalMultiCriteriaAgg(name, targetRng, args[1:], ctx)

	// ==================== 6. Financial Functions ====================
	case "NPV":
		if len(args) < 2 {
			return errRV("#VALUE!")
		}
		rv, _ := evalArgScalar(args, 0, ctx)
		if rv.Kind == ValError {
			return scalarRV(rv)
		}
		rate, rerr := coerceNumber(rv)
		if rerr != "" {
			return errRV(rerr)
		}
		if rate <= -1 {
			return errRV("#DIV/0!")
		}
		cfs, errCode := collectNumbersFromArgs(args[1:], ctx)
		if errCode != "" {
			return errRV(errCode)
		}
		npv := 0.0
		for i, cf := range cfs {
			npv += cf / math.Pow(1+rate, float64(i+1))
		}
		return scalarRV(NumVal(npv))

	case "IRR":
		if len(args) < 1 || len(args) > 2 {
			return errRV("#VALUE!")
		}
		cfs, errCode := collectNumbersFromArgs(args[:1], ctx)
		if errCode != "" {
			return errRV(errCode)
		}
		if len(cfs) < 2 {
			return errRV("#NUM!")
		}
		hasPos, hasNeg := false, false
		for _, cf := range cfs {
			if cf > 0 {
				hasPos = true
			} else if cf < 0 {
				hasNeg = true
			}
		}
		if !hasPos || !hasNeg {
			return errRV("#NUM!")
		}
		guess := 0.1
		if len(args) == 2 && args[1] != nil {
			gv, _ := evalArgScalar(args, 1, ctx)
			if gv.Kind == ValError {
				return scalarRV(gv)
			}
			g, gerr := coerceNumber(gv)
			if gerr != "" {
				return errRV(gerr)
			}
			guess = g
		}
		irr, ok := solveIRR(cfs, guess)
		if !ok {
			return errRV("#NUM!")
		}
		return scalarRV(NumVal(irr))

	case "PMT", "PV", "FV":
		if len(args) < 3 || len(args) > 5 {
			return errRV("#VALUE!")
		}
		nums := make([]float64, 5)
		for i := 0; i < len(args); i++ {
			if args[i] == nil {
				continue
			}
			v, _ := evalArgScalar(args, i, ctx)
			if v.Kind == ValError {
				return scalarRV(v)
			}
			f, ferr := coerceNumber(v)
			if ferr != "" {
				return errRV(ferr)
			}
			nums[i] = f
		}
		rate, nper, a3, a4 := nums[0], nums[1], nums[2], nums[3]
		payType := 0.0
		if nums[4] != 0 {
			payType = 1.0
		}
		switch name {
		case "PMT":
			pv, fv := a3, a4
			if nper == 0 {
				return errRV("#NUM!")
			}
			if rate == 0 {
				return scalarRV(NumVal(-(pv + fv) / nper))
			}
			pow := math.Pow(1+rate, nper)
			denom := (1 + rate*payType) * (pow - 1)
			if denom == 0 {
				return errRV("#NUM!")
			}
			return scalarRV(NumVal(-(pv*pow + fv) * rate / denom))
		case "PV":
			pmt, fv := a3, a4
			if rate == 0 {
				return scalarRV(NumVal(-(pmt*nper + fv)))
			}
			pow := math.Pow(1+rate, nper)
			if pow == 0 {
				return errRV("#NUM!")
			}
			annuity := pmt * (1 + rate*payType) * (pow - 1) / rate
			return scalarRV(NumVal(-(annuity + fv) / pow))
		case "FV":
			pmt, pv := a3, a4
			if rate == 0 {
				return scalarRV(NumVal(-(pv + pmt*nper)))
			}
			pow := math.Pow(1+rate, nper)
			annuity := pmt * (1 + rate*payType) * (pow - 1) / rate
			return scalarRV(NumVal(-(pv*pow + annuity)))
		}

	case "RATE":
		// RATE(nper, pmt, pv, [fv], [type], [guess])
		if len(args) < 3 || len(args) > 6 {
			return errRV("#VALUE!")
		}
		nums := []float64{0, 0, 0, 0, 0, 0.1}
		for i := 0; i < len(args); i++ {
			if args[i] == nil {
				continue
			}
			v, _ := evalArgScalar(args, i, ctx)
			if v.Kind == ValError {
				return scalarRV(v)
			}
			f, ferr := coerceNumber(v)
			if ferr != "" {
				return errRV(ferr)
			}
			nums[i] = f
		}
		nper, pmt, pv, fv := nums[0], nums[1], nums[2], nums[3]
		payType := 0.0
		if nums[4] != 0 {
			payType = 1.0
		}
		guess := nums[5]
		if nper <= 0 {
			return errRV("#NUM!")
		}
		r, ok := solveRATE(nper, pmt, pv, fv, payType, guess)
		if !ok {
			return errRV("#NUM!")
		}
		return scalarRV(NumVal(r))

	// ==================== 7. Text Functions ====================
	case "CONCAT", "CONCATENATE":
		var sb strings.Builder
		for _, arg := range args {
			if arg == nil {
				continue
			}
			rv := arg.eval(ctx)
			if !rv.isRange {
				if rv.scalar.Kind == ValError {
					return scalarRV(rv.scalar)
				}
				sb.WriteString(coerceString(rv.scalar))
				continue
			}
			var firstErr string
			rv.forEachCell(ctx, false, func(v Value) bool {
				if v.Kind == ValError {
					firstErr = v.Str
					return false
				}
				sb.WriteString(coerceString(v))
				return true
			})
			if firstErr != "" {
				return errRV(firstErr)
			}
		}
		return scalarRV(StrVal(sb.String()))

	case "TEXTJOIN":
		if len(args) < 3 {
			return errRV("#VALUE!")
		}
		dv, _ := evalArgScalar(args, 0, ctx)
		if dv.Kind == ValError {
			return scalarRV(dv)
		}
		delim := coerceString(dv)
		ignoreEmpty := true
		if args[1] != nil {
			iv, _ := evalArgScalar(args, 1, ctx)
			if iv.Kind == ValError {
				return scalarRV(iv)
			}
			b, berr := coerceBool(iv)
			if berr != "" {
				return errRV(berr)
			}
			ignoreEmpty = b
		}
		var parts []string
		for _, arg := range args[2:] {
			if arg == nil {
				if !ignoreEmpty {
					parts = append(parts, "")
				}
				continue
			}
			rv := arg.eval(ctx)
			var firstErr string
			rv.forEachCell(ctx, !ignoreEmpty, func(v Value) bool {
				if v.Kind == ValError {
					firstErr = v.Str
					return false
				}
				s := coerceString(v)
				if ignoreEmpty && s == "" {
					return true
				}
				parts = append(parts, s)
				return true
			})
			if firstErr != "" {
				return errRV(firstErr)
			}
		}
		return scalarRV(StrVal(strings.Join(parts, delim)))

	case "LEFT", "RIGHT":
		if len(args) < 1 || len(args) > 2 {
			return errRV("#VALUE!")
		}
		sv, _ := evalArgScalar(args, 0, ctx)
		if sv.Kind == ValError {
			return scalarRV(sv)
		}
		runes := []rune(coerceString(sv))
		count := 1
		if len(args) == 2 && args[1] != nil {
			cv, _ := evalArgScalar(args, 1, ctx)
			if cv.Kind == ValError {
				return scalarRV(cv)
			}
			cf, cerr := coerceNumber(cv)
			if cerr != "" {
				return errRV(cerr)
			}
			count = int(math.Trunc(cf))
		}
		if count < 0 {
			return errRV("#VALUE!")
		}
		if count >= len(runes) {
			return scalarRV(StrVal(string(runes)))
		}
		if name == "LEFT" {
			return scalarRV(StrVal(string(runes[:count])))
		}
		return scalarRV(StrVal(string(runes[len(runes)-count:])))

	case "MID":
		if len(args) != 3 {
			return errRV("#VALUE!")
		}
		sv, _ := evalArgScalar(args, 0, ctx)
		if sv.Kind == ValError {
			return scalarRV(sv)
		}
		stv, _ := evalArgScalar(args, 1, ctx)
		if stv.Kind == ValError {
			return scalarRV(stv)
		}
		lnv, _ := evalArgScalar(args, 2, ctx)
		if lnv.Kind == ValError {
			return scalarRV(lnv)
		}
		stf, serr := coerceNumber(stv)
		if serr != "" {
			return errRV(serr)
		}
		lnf, lerr := coerceNumber(lnv)
		if lerr != "" {
			return errRV(lerr)
		}
		start := int(math.Trunc(stf))
		length := int(math.Trunc(lnf))
		if start < 1 || length < 0 {
			return errRV("#VALUE!")
		}
		runes := []rune(coerceString(sv))
		if start-1 >= len(runes) || length == 0 {
			return scalarRV(StrVal(""))
		}
		end := start - 1 + length
		if end > len(runes) {
			end = len(runes)
		}
		return scalarRV(StrVal(string(runes[start-1 : end])))

	case "LEN":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		sv, _ := evalArgScalar(args, 0, ctx)
		if sv.Kind == ValError {
			return scalarRV(sv)
		}
		return scalarRV(NumVal(float64(len([]rune(coerceString(sv))))))

	case "TRIM":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		sv, _ := evalArgScalar(args, 0, ctx)
		if sv.Kind == ValError {
			return scalarRV(sv)
		}
		fields := strings.Fields(coerceString(sv))
		return scalarRV(StrVal(strings.Join(fields, " ")))

	case "UPPER", "LOWER", "PROPER":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		sv, _ := evalArgScalar(args, 0, ctx)
		if sv.Kind == ValError {
			return scalarRV(sv)
		}
		s := coerceString(sv)
		if name == "UPPER" {
			return scalarRV(StrVal(strings.ToUpper(s)))
		}
		if name == "LOWER" {
			return scalarRV(StrVal(strings.ToLower(s)))
		}
		var sb strings.Builder
		capNext := true
		for _, r := range s {
			if unicode.IsLetter(r) {
				if capNext {
					sb.WriteRune(unicode.ToUpper(r))
					capNext = false
				} else {
					sb.WriteRune(unicode.ToLower(r))
				}
			} else {
				sb.WriteRune(r)
				capNext = !unicode.IsDigit(r)
			}
		}
		return scalarRV(StrVal(sb.String()))

	case "SUBSTITUTE":
		if len(args) < 3 || len(args) > 4 {
			return errRV("#VALUE!")
		}
		tv, _ := evalArgScalar(args, 0, ctx)
		if tv.Kind == ValError {
			return scalarRV(tv)
		}
		ov, _ := evalArgScalar(args, 1, ctx)
		if ov.Kind == ValError {
			return scalarRV(ov)
		}
		nv, _ := evalArgScalar(args, 2, ctx)
		if nv.Kind == ValError {
			return scalarRV(nv)
		}
		text, oldS, newS := coerceString(tv), coerceString(ov), coerceString(nv)
		if oldS == "" {
			return scalarRV(StrVal(text))
		}
		if len(args) == 4 && args[3] != nil {
			iv, _ := evalArgScalar(args, 3, ctx)
			if iv.Kind == ValError {
				return scalarRV(iv)
			}
			inf, ierr := coerceNumber(iv)
			if ierr != "" {
				return errRV(ierr)
			}
			inst := int(math.Trunc(inf))
			if inst < 1 {
				return errRV("#VALUE!")
			}
			return scalarRV(StrVal(replaceNthOccurrence(text, oldS, newS, inst)))
		}
		return scalarRV(StrVal(strings.ReplaceAll(text, oldS, newS)))

	case "REPLACE":
		if len(args) != 4 {
			return errRV("#VALUE!")
		}
		tv, _ := evalArgScalar(args, 0, ctx)
		if tv.Kind == ValError {
			return scalarRV(tv)
		}
		sv, _ := evalArgScalar(args, 1, ctx)
		if sv.Kind == ValError {
			return scalarRV(sv)
		}
		lv, _ := evalArgScalar(args, 2, ctx)
		if lv.Kind == ValError {
			return scalarRV(lv)
		}
		nv, _ := evalArgScalar(args, 3, ctx)
		if nv.Kind == ValError {
			return scalarRV(nv)
		}
		sf, serr := coerceNumber(sv)
		if serr != "" {
			return errRV(serr)
		}
		lf, lerr := coerceNumber(lv)
		if lerr != "" {
			return errRV(lerr)
		}
		start := int(math.Trunc(sf))
		length := int(math.Trunc(lf))
		if start < 1 || length < 0 {
			return errRV("#VALUE!")
		}
		runes := []rune(coerceString(tv))
		repl := coerceString(nv)
		sIdx := start - 1
		if sIdx > len(runes) {
			sIdx = len(runes)
		}
		eIdx := sIdx + length
		if eIdx > len(runes) {
			eIdx = len(runes)
		}
		return scalarRV(StrVal(string(runes[:sIdx]) + repl + string(runes[eIdx:])))

	case "FIND", "SEARCH":
		if len(args) < 2 || len(args) > 3 {
			return errRV("#VALUE!")
		}
		fv, _ := evalArgScalar(args, 0, ctx)
		if fv.Kind == ValError {
			return scalarRV(fv)
		}
		wv, _ := evalArgScalar(args, 1, ctx)
		if wv.Kind == ValError {
			return scalarRV(wv)
		}
		start := 1
		if len(args) == 3 && args[2] != nil {
			sv, _ := evalArgScalar(args, 2, ctx)
			if sv.Kind == ValError {
				return scalarRV(sv)
			}
			sf, serr := coerceNumber(sv)
			if serr != "" {
				return errRV(serr)
			}
			start = int(math.Trunc(sf))
		}
		if start < 1 {
			return errRV("#VALUE!")
		}
		findStr := coerceString(fv)
		withinRunes := []rune(coerceString(wv))
		if findStr == "" {
			if start <= len(withinRunes)+1 {
				return scalarRV(NumVal(float64(start)))
			}
			return errRV("#VALUE!")
		}
		if start-1 >= len(withinRunes) {
			return errRV("#VALUE!")
		}
		sub := string(withinRunes[start-1:])
		if name == "FIND" {
			byteIdx := strings.Index(sub, findStr)
			if byteIdx < 0 {
				return errRV("#VALUE!")
			}
			runeOffset := len([]rune(sub[:byteIdx]))
			return scalarRV(NumVal(float64(start + runeOffset)))
		}
		// SEARCH: case-insensitive + optional Excel wildcards (*, ?)
		if strings.ContainsAny(findStr, "*?") {
			var sb strings.Builder
			sb.WriteString("(?is)")
			fr := []rune(findStr)
			for i := 0; i < len(fr); i++ {
				if fr[i] == '~' && i+1 < len(fr) {
					sb.WriteString(regexp.QuoteMeta(string(fr[i+1])))
					i++
				} else if fr[i] == '*' {
					sb.WriteString(".*?")
				} else if fr[i] == '?' {
					sb.WriteString(".")
				} else {
					sb.WriteString(regexp.QuoteMeta(string(fr[i])))
				}
			}
			if re, err := regexp.Compile(sb.String()); err == nil {
				if loc := re.FindStringIndex(sub); loc != nil {
					runeOffset := len([]rune(sub[:loc[0]]))
					return scalarRV(NumVal(float64(start + runeOffset)))
				}
			}
			return errRV("#VALUE!")
		}
		subLow := []rune(strings.ToLower(sub))
		findLow := []rune(strings.ToLower(findStr))
		for i := 0; i+len(findLow) <= len(subLow); i++ {
			ok := true
			for j := range findLow {
				if subLow[i+j] != findLow[j] {
					ok = false
					break
				}
			}
			if ok {
				return scalarRV(NumVal(float64(start + i)))
			}
		}
		return errRV("#VALUE!")

	case "REPT":
		if len(args) != 2 {
			return errRV("#VALUE!")
		}
		tv, _ := evalArgScalar(args, 0, ctx)
		if tv.Kind == ValError {
			return scalarRV(tv)
		}
		nv, _ := evalArgScalar(args, 1, ctx)
		if nv.Kind == ValError {
			return scalarRV(nv)
		}
		nf, nerr := coerceNumber(nv)
		if nerr != "" {
			return errRV(nerr)
		}
		cnt := int(math.Trunc(nf))
		if cnt < 0 || cnt > 32767 {
			return errRV("#VALUE!")
		}
		return scalarRV(StrVal(strings.Repeat(coerceString(tv), cnt)))

	case "VALUE":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		v, _ := evalArgScalar(args, 0, ctx)
		if v.Kind == ValError {
			return scalarRV(v)
		}
		if v.Kind == ValNumber {
			return scalarRV(v)
		}
		n, ok := parseFlexibleNumber(coerceString(v))
		if !ok {
			if dt, derr := coerceDateTime(v); derr == "" {
				return scalarRV(NumVal(timeToExcelSerial(dt)))
			}
			return errRV("#VALUE!")
		}
		return scalarRV(NumVal(n))

	case "TEXT":
		if len(args) != 2 {
			return errRV("#VALUE!")
		}
		vv, _ := evalArgScalar(args, 0, ctx)
		if vv.Kind == ValError {
			return scalarRV(vv)
		}
		fv, _ := evalArgScalar(args, 1, ctx)
		if fv.Kind == ValError {
			return scalarRV(fv)
		}
		return scalarRV(StrVal(FormatCellValue(vv, coerceString(fv))))

	// ==================== 8. Date & Time Functions ====================
	case "TODAY":
		now := ctx.ev.now
		d := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		return scalarRV(NumVal(math.Floor(timeToExcelSerial(d))))

	case "NOW":
		return scalarRV(NumVal(timeToExcelSerial(ctx.ev.now)))

	case "DATE":
		if len(args) != 3 {
			return errRV("#VALUE!")
		}
		yv, _ := evalArgScalar(args, 0, ctx)
		if yv.Kind == ValError {
			return scalarRV(yv)
		}
		mv, _ := evalArgScalar(args, 1, ctx)
		if mv.Kind == ValError {
			return scalarRV(mv)
		}
		dv, _ := evalArgScalar(args, 2, ctx)
		if dv.Kind == ValError {
			return scalarRV(dv)
		}
		yf, yerr := coerceNumber(yv)
		if yerr != "" {
			return errRV(yerr)
		}
		mf, merr := coerceNumber(mv)
		if merr != "" {
			return errRV(merr)
		}
		df, derr := coerceNumber(dv)
		if derr != "" {
			return errRV(derr)
		}
		yr := int(math.Trunc(yf))
		if yr >= 0 && yr < 1900 {
			yr += 1900
		}
		if yr < 1900 || yr > 9999 {
			return errRV("#NUM!")
		}
		dt := time.Date(yr, time.Month(int(math.Trunc(mf))), int(math.Trunc(df)), 0, 0, 0, 0, time.UTC)
		return scalarRV(NumVal(math.Floor(timeToExcelSerial(dt))))

	case "YEAR", "MONTH", "DAY":
		if len(args) != 1 {
			return errRV("#VALUE!")
		}
		v, _ := evalArgScalar(args, 0, ctx)
		dt, derr := coerceDateTime(v)
		if derr != "" {
			return errRV(derr)
		}
		switch name {
		case "YEAR":
			return scalarRV(NumVal(float64(dt.Year())))
		case "MONTH":
			return scalarRV(NumVal(float64(dt.Month())))
		default:
			return scalarRV(NumVal(float64(dt.Day())))
		}

	case "EDATE", "EOMONTH":
		if len(args) != 2 {
			return errRV("#VALUE!")
		}
		dv, _ := evalArgScalar(args, 0, ctx)
		dt, derr := coerceDateTime(dv)
		if derr != "" {
			return errRV(derr)
		}
		mv, _ := evalArgScalar(args, 1, ctx)
		if mv.Kind == ValError {
			return scalarRV(mv)
		}
		mf, merr := coerceNumber(mv)
		if merr != "" {
			return errRV(merr)
		}
		months := int(math.Trunc(mf))
		targetMonthFirst := time.Date(dt.Year(), dt.Month()+time.Month(months), 1, 0, 0, 0, 0, time.UTC)
		lastOfTargetMonth := time.Date(targetMonthFirst.Year(), targetMonthFirst.Month()+1, 0, 0, 0, 0, 0, time.UTC)
		if name == "EOMONTH" {
			return scalarRV(NumVal(math.Floor(timeToExcelSerial(lastOfTargetMonth))))
		}
		day := dt.Day()
		if day > lastOfTargetMonth.Day() {
			day = lastOfTargetMonth.Day()
		}
		ed := time.Date(targetMonthFirst.Year(), targetMonthFirst.Month(), day, 0, 0, 0, 0, time.UTC)
		return scalarRV(NumVal(math.Floor(timeToExcelSerial(ed))))

	case "DAYS":
		if len(args) != 2 {
			return errRV("#VALUE!")
		}
		evEnd, _ := evalArgScalar(args, 0, ctx)
		dtEnd, eerr := coerceDateTime(evEnd)
		if eerr != "" {
			return errRV(eerr)
		}
		evStart, _ := evalArgScalar(args, 1, ctx)
		dtStart, serr := coerceDateTime(evStart)
		if serr != "" {
			return errRV(serr)
		}
		diff := math.Floor(timeToExcelSerial(dtEnd)) - math.Floor(timeToExcelSerial(dtStart))
		return scalarRV(NumVal(diff))

	default:
		return errRV("#NAME?")
	}
	return errRV("#NAME?")
}

// ---------- Lookup, Multi-Criteria & Financial Helpers ----------

func matchInVector(ctx evalContext, needle Value, vec runtimeVal, length int, isRowVec bool, matchType int) int {
	getAt := func(i int) Value {
		if isRowVec {
			return vec.at(ctx, 0, i)
		}
		return vec.at(ctx, i, 0)
	}
	return matchAtAccessor(needle, length, getAt, matchType)
}

func matchInTableColOrRow(ctx evalContext, needle Value, tbl runtimeVal, length int, isFirstRow bool, matchType int) int {
	getAt := func(i int) Value {
		if isFirstRow {
			return tbl.at(ctx, 0, i)
		}
		return tbl.at(ctx, i, 0)
	}
	return matchAtAccessor(needle, length, getAt, matchType)
}

func matchAtAccessor(needle Value, length int, getAt func(int) Value, matchType int) int {
	if matchType == 0 {
		var wildRe *regexp.Regexp
		if needle.Kind == ValString && (strings.Contains(needle.Str, "*") || strings.Contains(needle.Str, "?")) {
			wildRe = compileExcelWildcard(needle.Str)
		}
		for i := 0; i < length; i++ {
			cand := getAt(i)
			if cand.Kind == ValError || cand.Kind != needle.Kind {
				continue
			}
			if wildRe != nil {
				if wildRe.MatchString(cand.Str) {
					return i
				}
				continue
			}
			if compareExcelValues(cand, needle) == 0 {
				return i
			}
		}
		return -1
	}

	best := -1
	for i := 0; i < length; i++ {
		cand := getAt(i)
		if cand.Kind == ValError || cand.Kind != needle.Kind {
			continue
		}
		cmp := compareExcelValues(cand, needle)
		if cmp == 0 {
			best = i
			if matchType < 0 {
				return i
			}
		} else if matchType > 0 {
			if cmp < 0 {
				best = i
			} else {
				break
			}
		} else { // matchType < 0 (descending)
			if cmp > 0 {
				best = i
			} else {
				break
			}
		}
	}
	return best
}

func xlookupIndex(ctx evalContext, needle Value, lookArr runtimeVal, length int, isHoriz bool, matchMode, searchMode int) int {
	getAt := func(i int) Value {
		if isHoriz {
			return lookArr.at(ctx, 0, i)
		}
		return lookArr.at(ctx, i, 0)
	}
	var wildRe *regexp.Regexp
	if matchMode == 2 && needle.Kind == ValString {
		wildRe = compileExcelWildcard(needle.Str)
	}

	start, end, step := 0, length, 1
	if searchMode == -1 {
		start, end, step = length-1, -1, -1
	}

	bestNextIdx := -1
	var bestNextVal Value
	for i := start; i != end; i += step {
		cand := getAt(i)
		if cand.Kind == ValError {
			continue
		}
		if wildRe != nil {
			if cand.Kind == ValString && wildRe.MatchString(cand.Str) {
				return i
			}
			continue
		}
		if cand.Kind != needle.Kind {
			continue
		}
		cmp := compareExcelValues(cand, needle)
		if cmp == 0 {
			return i
		}
		if matchMode == -1 && cmp < 0 {
			if bestNextIdx < 0 || compareExcelValues(cand, bestNextVal) > 0 {
				bestNextIdx = i
				bestNextVal = cand
			}
		} else if matchMode == 1 && cmp > 0 {
			if bestNextIdx < 0 || compareExcelValues(cand, bestNextVal) < 0 {
				bestNextIdx = i
				bestNextVal = cand
			}
		}
	}
	return bestNextIdx
}

func evalMultiCriteriaAgg(fnName string, targetRng runtimeVal, pairArgs []exprNode, ctx evalContext) runtimeVal {
	numPairs := len(pairArgs) / 2
	critRanges := make([]runtimeVal, numPairs)
	matchers := make([]func(Value) bool, numPairs)

	var rows, cols int
	hasTarget := fnName != "COUNTIFS"
	if hasTarget {
		rows, cols = targetRng.dims()
	}

	for p := 0; p < numPairs; p++ {
		cr, _ := evalArgRaw(pairArgs, p*2, ctx)
		if code, isErr := cr.isError(); isErr {
			return errRV(code)
		}
		r, c := cr.dims()
		if p == 0 && !hasTarget {
			rows, cols = r, c
		} else if r != rows || c != cols {
			return errRV("#VALUE!")
		}
		cv, _ := evalArgScalar(pairArgs, p*2+1, ctx)
		critRanges[p] = cr
		matchers[p] = buildCriteriaMatcher(cv)
	}

	cnt := 0
	sum := 0.0
	minVal := math.Inf(1)
	maxVal := math.Inf(-1)
	hasMinMax := false

	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			allMatch := true
			for p := 0; p < numPairs; p++ {
				if !matchers[p](critRanges[p].at(ctx, r, c)) {
					allMatch = false
					break
				}
			}
			if !allMatch {
				continue
			}
			if !hasTarget {
				cnt++
				continue
			}
			tv := targetRng.at(ctx, r, c)
			if tv.Kind == ValError {
				return scalarRV(tv)
			}
			if tv.Kind == ValNumber {
				cnt++
				sum += tv.Num
				if tv.Num < minVal {
					minVal = tv.Num
				}
				if tv.Num > maxVal {
					maxVal = tv.Num
				}
				hasMinMax = true
			}
		}
	}

	switch fnName {
	case "COUNTIFS":
		return scalarRV(NumVal(float64(cnt)))
	case "SUMIFS":
		return scalarRV(NumVal(sum))
	case "AVERAGEIFS":
		if cnt == 0 {
			return errRV("#DIV/0!")
		}
		return scalarRV(NumVal(sum / float64(cnt)))
	case "MINIFS":
		if !hasMinMax {
			return scalarRV(NumVal(0))
		}
		return scalarRV(NumVal(minVal))
	case "MAXIFS":
		if !hasMinMax {
			return scalarRV(NumVal(0))
		}
		return scalarRV(NumVal(maxVal))
	default:
		return errRV("#NAME?")
	}
}

func solveIRR(cfs []float64, guess float64) (float64, bool) {
	npvAt := func(r float64) (f, df float64) {
		for t, cf := range cfs {
			tf := float64(t)
			denom := math.Pow(1+r, tf)
			f += cf / denom
			if t > 0 {
				df -= tf * cf / math.Pow(1+r, tf+1)
			}
		}
		return f, df
	}
	r := guess
	if r <= -0.9999 {
		r = 0.1
	}
	for iter := 0; iter < 100; iter++ {
		f, df := npvAt(r)
		if math.Abs(f) < 1e-9 {
			return r, true
		}
		if math.Abs(df) < 1e-14 {
			break
		}
		next := r - f/df
		if next <= -0.9999 {
			next = (r - 0.9999) / 2.0
		}
		if math.Abs(next-r) < 1e-10 {
			return next, true
		}
		r = next
	}
	// Bisection fallback across [-0.95, 10.0]
	lo, hi := -0.95, 10.0
	fLo, _ := npvAt(lo)
	fHi, _ := npvAt(hi)
	if fLo*fHi > 0 {
		return 0, false
	}
	for iter := 0; iter < 100; iter++ {
		mid := (lo + hi) / 2.0
		fm, _ := npvAt(mid)
		if math.Abs(fm) < 1e-9 || (hi-lo) < 1e-10 {
			return mid, true
		}
		if fLo*fm <= 0 {
			hi = mid
			fHi = fm
		} else {
			lo = mid
			fLo = fm
		}
		_ = fHi
	}
	return (lo + hi) / 2.0, true
}

func solveRATE(nper, pmt, pv, fv, payType, guess float64) (float64, bool) {
	evalTVM := func(r float64) float64 {
		if math.Abs(r) < 1e-12 {
			return pv + pmt*nper + fv
		}
		pow := math.Pow(1+r, nper)
		return pv*pow + pmt*(1+r*payType)*(pow-1)/r + fv
	}
	r := guess
	if r <= -0.9999 {
		r = 0.1
	}
	for iter := 0; iter < 100; iter++ {
		f := evalTVM(r)
		if math.Abs(f) < 1e-8 {
			return r, true
		}
		eps := 1e-7
		df := (evalTVM(r+eps) - evalTVM(r-eps)) / (2 * eps)
		if math.Abs(df) < 1e-14 {
			break
		}
		next := r - f/df
		if next <= -0.9999 {
			next = (r - 0.9999) / 2.0
		}
		if math.Abs(next-r) < 1e-10 {
			return next, true
		}
		r = next
	}
	return 0, false
}

func replaceNthOccurrence(text, oldS, newS string, n int) string {
	count := 0
	offset := 0
	for {
		idx := strings.Index(text[offset:], oldS)
		if idx < 0 {
			return text
		}
		count++
		if count == n {
			pos := offset + idx
			return text[:pos] + newS + text[pos+len(oldS):]
		}
		offset += idx + len(oldS)
	}
}

// ---------- Number & Date Formatting (`FormatCellValue`) ----------

func isDateFormatPattern(pattern string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	if p == "" || p == "general" {
		return false
	}
	if p == "date" {
		return true
	}
	return strings.Contains(p, "yy") || (strings.Contains(p, "mm") && strings.Contains(p, "dd"))
}

// FormatCellValue formats a spreadsheet Value according to an Excel number/date format pattern.
func FormatCellValue(val Value, pattern string) string {
	switch val.Kind {
	case ValEmpty:
		return ""
	case ValError, ValString:
		return val.Str
	case ValBool:
		if val.Bool {
			return "TRUE"
		}
		return "FALSE"
	case ValNumber:
		if math.IsNaN(val.Num) || math.IsInf(val.Num, 0) {
			return "#NUM!"
		}
	}

	p := strings.TrimSpace(pattern)
	if p == "" || strings.EqualFold(p, "general") {
		return val.RawString()
	}

	// Handle positive;negative;zero sections if present
	sections := strings.Split(p, ";")
	num := val.Num
	activeSection := sections[0]
	explicitNegSection := false
	if num < 0 && len(sections) >= 2 {
		activeSection = sections[1]
		num = math.Abs(num)
		explicitNegSection = true
	} else if num == 0 && len(sections) >= 3 {
		activeSection = sections[2]
	}

	// Strip color tags like [Red]
	if lb := strings.IndexByte(activeSection, '['); lb >= 0 {
		if rb := strings.IndexByte(activeSection[lb:], ']'); rb > 0 {
			activeSection = activeSection[:lb] + activeSection[lb+rb+1:]
		}
	}
	// Strip literal quotes e.g. "¥"#,##0.00 -> ¥#,##0.00
	cleanSec := strings.ReplaceAll(activeSection, `"`, "")
	low := strings.ToLower(cleanSec)

	// Date formatting
	if isDateFormatPattern(low) {
		dt := excelSerialToTime(val.Num)
		out := cleanSec
		r := strings.NewReplacer(
			"yyyy", fmt.Sprintf("%04d", dt.Year()),
			"YYYY", fmt.Sprintf("%04d", dt.Year()),
			"yy", fmt.Sprintf("%02d", dt.Year()%100),
			"YY", fmt.Sprintf("%02d", dt.Year()%100),
			"mm", fmt.Sprintf("%02d", int(dt.Month())),
			"MM", fmt.Sprintf("%02d", int(dt.Month())),
			"dd", fmt.Sprintf("%02d", dt.Day()),
			"DD", fmt.Sprintf("%02d", dt.Day()),
			"m", strconv.Itoa(int(dt.Month())),
			"d", strconv.Itoa(dt.Day()),
		)
		return r.Replace(out)
	}

	// Shorthand named aliases
	switch low {
	case "currency", "cny", "rmb":
		cleanSec = "¥#,##0.00"
		low = cleanSec
	case "usd":
		cleanSec = "$#,##0.00"
		low = cleanSec
	case "percent", "pct":
		cleanSec = "0.00%"
		low = cleanSec
	case "integer", "int":
		cleanSec = "#,##0"
		low = cleanSec
	}

	isPercent := strings.Contains(cleanSec, "%")
	if isPercent {
		num *= 100.0
	}

	useComma := strings.Contains(cleanSec, ",")
	decimals := 0
	if dot := strings.IndexByte(cleanSec, '.'); dot >= 0 {
		for i := dot + 1; i < len(cleanSec); i++ {
			c := cleanSec[i]
			if c == '0' || c == '#' {
				decimals++
			} else {
				break
			}
		}
	}

	prefix := ""
	switch {
	case strings.Contains(cleanSec, "¥") || strings.Contains(cleanSec, "￥"):
		prefix = "¥"
	case strings.Contains(cleanSec, "$"):
		prefix = "$"
	case strings.Contains(cleanSec, "€"):
		prefix = "€"
	}

	parensNeg := explicitNegSection && strings.Contains(cleanSec, "(") && strings.Contains(cleanSec, ")")
	negSign := ""
	if num < 0 {
		negSign = "-"
		num = math.Abs(num)
	} else if explicitNegSection && strings.Contains(cleanSec, "-") {
		negSign = "-"
	}

	formatted := formatFloatFixed(num, decimals, useComma)
	if isPercent {
		formatted += "%"
	}
	if parensNeg {
		return "(" + prefix + formatted + ")"
	}
	return negSign + prefix + formatted
}

func formatFloatFixed(absNum float64, decimals int, thousands bool) string {
	if decimals < 0 {
		decimals = 0
	}
	if decimals > 12 {
		decimals = 12
	}
	factor := math.Pow(10, float64(decimals))
	rounded := math.Floor(absNum*factor+0.5+1e-12) / factor
	raw := strconv.FormatFloat(rounded, 'f', decimals, 64)
	if !thousands {
		return raw
	}
	parts := strings.SplitN(raw, ".", 2)
	intPart := parts[0]
	if len(intPart) > 3 {
		var sb strings.Builder
		rem := len(intPart) % 3
		if rem > 0 {
			sb.WriteString(intPart[:rem])
			if len(intPart) > rem {
				sb.WriteByte(',')
			}
		}
		for i := rem; i < len(intPart); i += 3 {
			sb.WriteString(intPart[i : i+3])
			if i+3 < len(intPart) {
				sb.WriteByte(',')
			}
		}
		intPart = sb.String()
	}
	if len(parts) == 2 {
		return intPart + "." + parts[1]
	}
	return intPart
}

// RewriteSheetRefsInFormula updates cross-sheet references when a worksheet is renamed.
func RewriteSheetRefsInFormula(formula, oldName, newName string) string {
	if strings.TrimSpace(formula) == "" || oldName == "" || newName == "" || oldName == newName {
		return formula
	}
	needsQuote := strings.ContainsAny(newName, " \t!':+-*/^&=<>(),;")
	var newPrefix string
	if needsQuote {
		newPrefix = "'" + strings.ReplaceAll(newName, "'", "''") + "'!"
	} else {
		newPrefix = newName + "!"
	}
	oldQuoted := "'" + strings.ReplaceAll(oldName, "'", "''") + "'!"
	oldBare := oldName + "!"
	out := strings.ReplaceAll(formula, oldQuoted, newPrefix)
	out = strings.ReplaceAll(out, oldBare, newPrefix)
	return out
}
