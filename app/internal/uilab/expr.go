package uilab

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ExprFunc is a compiled zero-reflection expression closure.
type ExprFunc func(env *EvalEnv) float64

// SymbolTable maps variable identifiers to dense integer slots in EvalEnv so
// inner curve/mesh evaluation loops run with direct slice loads (zero map lookups).
type SymbolTable struct {
	byName   map[string]int
	names    []string
	declared map[int]bool
}

// NewSymbolTable constructs a fresh SymbolTable.
func NewSymbolTable() *SymbolTable {
	return &SymbolTable{
		byName:   make(map[string]int, 16),
		declared: make(map[int]bool, 16),
	}
}

// Intern returns the dense slot index for name, allocating one if needed.
func (s *SymbolTable) Intern(name string) int {
	if idx, ok := s.byName[name]; ok {
		return idx
	}
	idx := len(s.names)
	s.byName[name] = idx
	s.names = append(s.names, name)
	return idx
}

// Declare interns name and marks it statically declared (control, <Let>, or loop var).
func (s *SymbolTable) Declare(name string) int {
	idx := s.Intern(name)
	s.declared[idx] = true
	return idx
}

// IsDeclared reports whether slot was statically declared.
func (s *SymbolTable) IsDeclared(slot int) bool {
	return s != nil && s.declared[slot]
}

// Lookup finds an existing slot for name.
func (s *SymbolTable) Lookup(name string) (int, bool) {
	if s == nil {
		return -1, false
	}
	idx, ok := s.byName[name]
	return idx, ok
}

// Name returns the identifier name for slot.
func (s *SymbolTable) Name(slot int) string {
	if s == nil || slot < 0 || slot >= len(s.names) {
		return ""
	}
	return s.names[slot]
}

// Len returns total interned symbol slots.
func (s *SymbolTable) Len() int {
	if s == nil {
		return 0
	}
	return len(s.names)
}

// EvalEnv holds slot-indexed scalar, string, and array bindings during Lab evaluation.
type EvalEnv struct {
	Syms       *SymbolTable
	Vars       []float64
	Defined    []bool
	Strings    []string
	HasString  []bool
	ArraySlots [][]float64
	Arrays     map[string][]float64
	Fallback   map[string]float64
}

// NewEvalEnv allocates an EvalEnv sized to syms.
func NewEvalEnv(syms *SymbolTable) *EvalEnv {
	n := 0
	if syms != nil {
		n = syms.Len()
	}
	return &EvalEnv{
		Syms:       syms,
		Vars:       make([]float64, n),
		Defined:    make([]bool, n),
		Strings:    make([]string, n),
		HasString:  make([]bool, n),
		ArraySlots: make([][]float64, n),
		Arrays:     make(map[string][]float64),
	}
}

// SetNumber binds a scalar float64 by variable name.
func (e *EvalEnv) SetNumber(name string, v float64) {
	if e == nil {
		return
	}
	if e.Syms != nil {
		if slot, ok := e.Syms.Lookup(name); ok && slot < len(e.Vars) {
			e.Vars[slot] = v
			e.Defined[slot] = true
			return
		}
	}
	if e.Fallback == nil {
		e.Fallback = make(map[string]float64)
	}
	e.Fallback[name] = v
}

// SetSlot sets a slot directly (used inside tight plot/mesh loops).
func (e *EvalEnv) SetSlot(slot int, v float64) {
	if slot >= 0 && slot < len(e.Vars) {
		e.Vars[slot] = v
		e.Defined[slot] = true
	}
}

// SetValue binds a Value union (number, string, or bool) by variable name.
func (e *EvalEnv) SetValue(name string, val Value) {
	if e == nil {
		return
	}
	f := val.AsFloat()
	if e.Syms != nil {
		if slot, ok := e.Syms.Lookup(name); ok && slot < len(e.Vars) {
			e.Vars[slot] = f
			e.Defined[slot] = true
			if val.Kind == KindString {
				e.Strings[slot] = val.Str
				e.HasString[slot] = true
			} else {
				e.Strings[slot] = val.AsString()
				e.HasString[slot] = false
			}
			return
		}
	}
	if e.Fallback == nil {
		e.Fallback = make(map[string]float64)
	}
	e.Fallback[name] = f
}

// SetArray binds a []float64 series exported from <Script>.
func (e *EvalEnv) SetArray(name string, arr []float64) {
	if e == nil {
		return
	}
	if e.Arrays == nil {
		e.Arrays = make(map[string][]float64)
	}
	e.Arrays[name] = arr
	if e.Syms != nil {
		if slot, ok := e.Syms.Lookup(name); ok && slot < len(e.ArraySlots) {
			e.ArraySlots[slot] = arr
		}
	}
}

// GetNumber looks up a scalar binding by name.
func (e *EvalEnv) GetNumber(name string) (float64, bool) {
	if e == nil {
		return 0, false
	}
	if e.Syms != nil {
		if slot, ok := e.Syms.Lookup(name); ok && slot < len(e.Vars) {
			if e.Defined[slot] {
				return e.Vars[slot], true
			}
		}
	}
	if e.Fallback != nil {
		v, ok := e.Fallback[name]
		return v, ok
	}
	return 0, false
}

// CompiledExpr wraps a compiled closure together with its free variable slots
// so forward-reference and <Script> output checks need zero AST re-walks.
type CompiledExpr struct {
	Raw       string
	Fn        ExprFunc
	FreeSlots []int
	IsConst   bool
	ConstVal  float64
}

// Eval evaluates the compiled expression against env.
func (c *CompiledExpr) Eval(env *EvalEnv) float64 {
	if c == nil || c.Fn == nil {
		return math.NaN()
	}
	return c.Fn(env)
}

// MissingVars returns the names of any free variable slots not currently defined
// in env (neither scalar Defined nor array bound).
func (c *CompiledExpr) MissingVars(env *EvalEnv) []string {
	if c == nil || len(c.FreeSlots) == 0 {
		return nil
	}
	var missing []string
	for _, slot := range c.FreeSlots {
		if env != nil {
			if slot >= 0 && slot < len(env.Defined) && env.Defined[slot] {
				continue
			}
			if slot >= 0 && slot < len(env.ArraySlots) && env.ArraySlots[slot] != nil {
				continue
			}
			if env.Syms != nil && env.Fallback != nil {
				name := env.Syms.Name(slot)
				if _, ok := env.Fallback[name]; ok {
					continue
				}
			}
		}
		name := ""
		if env != nil && env.Syms != nil {
			name = env.Syms.Name(slot)
		}
		if name == "" {
			name = fmt.Sprintf("$%d", slot)
		}
		missing = append(missing, name)
	}
	return missing
}

// CompileExpr compiles a standalone mathematical expression into a fast Go closure.
func CompileExpr(src string) (*CompiledExpr, error) {
	syms := NewSymbolTable()
	return CompileExprWithSymbols(src, syms, nil)
}

// CompileExprWithSymbols compiles src against syms, treating localVars (such as
// plot x="t" or mesh u,v) as bound local parameters rather than free outer vars.
func CompileExprWithSymbols(src string, syms *SymbolTable, localVars []string) (*CompiledExpr, error) {
	trimmed := strings.TrimSpace(src)
	if trimmed == "" {
		return nil, fmt.Errorf("empty expression")
	}
	if syms == nil {
		syms = NewSymbolTable()
	}
	tokens, err := tokenizeExpr(trimmed)
	if err != nil {
		return nil, err
	}
	p := &exprParser{
		tokens:   tokens,
		syms:     syms,
		boundSet: make(map[int]bool, len(localVars)+2),
		freeSeen: make(map[int]bool, 4),
	}
	for _, lv := range localVars {
		if lv != "" {
			slot := syms.Intern(lv)
			p.boundSet[slot] = true
		}
	}
	node, err := p.parseTernary()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != tokEOF {
		return nil, fmt.Errorf("unexpected token %q at offset %d", p.peek().text, p.peek().pos)
	}
	return &CompiledExpr{
		Raw:       trimmed,
		Fn:        node.fn,
		FreeSlots: p.freeSlots,
		IsConst:   node.isConst,
		ConstVal:  node.val,
	}, nil
}

type tokKind uint8

const (
	tokEOF tokKind = iota
	tokNumber
	tokString
	tokIdent
	tokLParen
	tokRParen
	tokLBracket
	tokRBracket
	tokComma
	tokQuestion
	tokColon
	tokPlus
	tokMinus
	tokStar
	tokSlash
	tokPercent
	tokCaret
	tokBang
	tokLT
	tokLTE
	tokGT
	tokGTE
	tokEQ
	tokNEQ
	tokAnd
	tokOr
)

type exprToken struct {
	kind tokKind
	text string
	num  float64
	pos  int
}

func tokenizeExpr(src string) ([]exprToken, error) {
	tokens := make([]exprToken, 0, 16)
	n := len(src)
	i := 0
	for i < n {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		start := i
		// Number literal: 123, 3.14, .5, 1e-5
		if (c >= '0' && c <= '9') || (c == '.' && i+1 < n && src[i+1] >= '0' && src[i+1] <= '9') {
			for i < n && src[i] >= '0' && src[i] <= '9' {
				i++
			}
			if i < n && src[i] == '.' {
				i++
				for i < n && src[i] >= '0' && src[i] <= '9' {
					i++
				}
			}
			if i < n && (src[i] == 'e' || src[i] == 'E') {
				expStart := i
				i++
				if i < n && (src[i] == '+' || src[i] == '-') {
					i++
				}
				digits := 0
				for i < n && src[i] >= '0' && src[i] <= '9' {
					i++
					digits++
				}
				if digits == 0 {
					i = expStart
				}
			}
			lit := src[start:i]
			val, err := strconv.ParseFloat(lit, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid number %q at offset %d", lit, start)
			}
			tokens = append(tokens, exprToken{kind: tokNumber, text: lit, num: val, pos: start})
			continue
		}

		// String literal for Choice/Tabs comparison (e.g. mode == "AgX" or mode == 'sRGB')
		if c == '"' || c == '\'' {
			quote := c
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				ch := src[i]
				if ch == '\\' && i+1 < n {
					i++
					sb.WriteByte(src[i])
					i++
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
				return nil, fmt.Errorf("unterminated string literal at offset %d", start)
			}
			tokens = append(tokens, exprToken{kind: tokString, text: sb.String(), pos: start})
			continue
		}

		// Identifier (including Math.sin / Math.PI normalization)
		if isIdentStart(c) {
			for i < n && isIdentCont(src[i]) {
				i++
			}
			ident := src[start:i]
			// Forgiveness: Math.<member> -> <member>
			if (ident == "Math" || ident == "math") && i < n && src[i] == '.' {
				dotPos := i
				j := i + 1
				if j < n && isIdentStart(src[j]) {
					for j < n && isIdentCont(src[j]) {
						j++
					}
					member := src[dotPos+1 : j]
					i = j
					if tok, ok := resolveMathMemberToken(member, start); ok {
						tokens = append(tokens, tok)
						continue
					}
					ident = strings.ToLower(member)
				}
			}
			tokens = append(tokens, exprToken{kind: tokIdent, text: ident, pos: start})
			continue
		}

		switch c {
		case '(':
			tokens = append(tokens, exprToken{kind: tokLParen, text: "(", pos: start})
			i++
		case ')':
			tokens = append(tokens, exprToken{kind: tokRParen, text: ")", pos: start})
			i++
		case '[':
			tokens = append(tokens, exprToken{kind: tokLBracket, text: "[", pos: start})
			i++
		case ']':
			tokens = append(tokens, exprToken{kind: tokRBracket, text: "]", pos: start})
			i++
		case ',':
			tokens = append(tokens, exprToken{kind: tokComma, text: ",", pos: start})
			i++
		case '?':
			tokens = append(tokens, exprToken{kind: tokQuestion, text: "?", pos: start})
			i++
		case ':':
			tokens = append(tokens, exprToken{kind: tokColon, text: ":", pos: start})
			i++
		case '+':
			tokens = append(tokens, exprToken{kind: tokPlus, text: "+", pos: start})
			i++
		case '-':
			tokens = append(tokens, exprToken{kind: tokMinus, text: "-", pos: start})
			i++
		case '*':
			if i+1 < n && src[i+1] == '*' {
				tokens = append(tokens, exprToken{kind: tokCaret, text: "**", pos: start})
				i += 2
			} else {
				tokens = append(tokens, exprToken{kind: tokStar, text: "*", pos: start})
				i++
			}
		case '/':
			tokens = append(tokens, exprToken{kind: tokSlash, text: "/", pos: start})
			i++
		case '%':
			tokens = append(tokens, exprToken{kind: tokPercent, text: "%", pos: start})
			i++
		case '^':
			tokens = append(tokens, exprToken{kind: tokCaret, text: "^", pos: start})
			i++
		case '!':
			if i+1 < n && src[i+1] == '=' {
				if i+2 < n && src[i+2] == '=' {
					tokens = append(tokens, exprToken{kind: tokNEQ, text: "!==", pos: start})
					i += 3
				} else {
					tokens = append(tokens, exprToken{kind: tokNEQ, text: "!=", pos: start})
					i += 2
				}
			} else {
				tokens = append(tokens, exprToken{kind: tokBang, text: "!", pos: start})
				i++
			}
		case '<':
			if i+1 < n && src[i+1] == '=' {
				tokens = append(tokens, exprToken{kind: tokLTE, text: "<=", pos: start})
				i += 2
			} else {
				tokens = append(tokens, exprToken{kind: tokLT, text: "<", pos: start})
				i++
			}
		case '>':
			if i+1 < n && src[i+1] == '=' {
				tokens = append(tokens, exprToken{kind: tokGTE, text: ">=", pos: start})
				i += 2
			} else {
				tokens = append(tokens, exprToken{kind: tokGT, text: ">", pos: start})
				i++
			}
		case '=':
			if i+1 < n && src[i+1] == '=' {
				if i+2 < n && src[i+2] == '=' {
					tokens = append(tokens, exprToken{kind: tokEQ, text: "===", pos: start})
					i += 3
				} else {
					tokens = append(tokens, exprToken{kind: tokEQ, text: "==", pos: start})
					i += 2
				}
			} else {
				return nil, fmt.Errorf("unexpected '=' at offset %d (use '==' for comparison)", start)
			}
		case '&':
			if i+1 < n && src[i+1] == '&' {
				tokens = append(tokens, exprToken{kind: tokAnd, text: "&&", pos: start})
				i += 2
			} else {
				return nil, fmt.Errorf("unexpected '&' at offset %d (use '&&')", start)
			}
		case '|':
			if i+1 < n && src[i+1] == '|' {
				tokens = append(tokens, exprToken{kind: tokOr, text: "||", pos: start})
				i += 2
			} else {
				return nil, fmt.Errorf("unexpected '|' at offset %d (use '||')", start)
			}
		default:
			return nil, fmt.Errorf("unexpected character %q at offset %d", c, start)
		}
	}
	tokens = append(tokens, exprToken{kind: tokEOF, pos: n})
	return tokens, nil
}

func resolveMathMemberToken(member string, pos int) (exprToken, bool) {
	switch member {
	case "PI", "pi":
		return exprToken{kind: tokNumber, text: "Math.PI", num: math.Pi, pos: pos}, true
	case "TAU", "tau":
		return exprToken{kind: tokNumber, text: "Math.TAU", num: 2 * math.Pi, pos: pos}, true
	case "E", "e":
		return exprToken{kind: tokNumber, text: "Math.E", num: math.E, pos: pos}, true
	case "LN2":
		return exprToken{kind: tokNumber, text: "Math.LN2", num: math.Ln2, pos: pos}, true
	case "LN10":
		return exprToken{kind: tokNumber, text: "Math.LN10", num: math.Ln10, pos: pos}, true
	case "LOG2E":
		return exprToken{kind: tokNumber, text: "Math.LOG2E", num: math.Log2E, pos: pos}, true
	case "LOG10E":
		return exprToken{kind: tokNumber, text: "Math.LOG10E", num: math.Log10E, pos: pos}, true
	case "SQRT2":
		return exprToken{kind: tokNumber, text: "Math.SQRT2", num: math.Sqrt2, pos: pos}, true
	case "SQRT1_2":
		return exprToken{kind: tokNumber, text: "Math.SQRT1_2", num: 1 / math.Sqrt2, pos: pos}, true
	default:
		return exprToken{}, false
	}
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentCont(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

// exprNode carries a compiled closure plus optional constant-fold / string-compare metadata.
type exprNode struct {
	fn       ExprFunc
	isConst  bool
	val      float64
	isStrLit bool
	strLit   string
	isVarRef bool
	varSlot  int
	varName  string
}

func constNode(v float64) exprNode {
	return exprNode{
		fn:      func(*EvalEnv) float64 { return v },
		isConst: true,
		val:     v,
	}
}

func isTruthy(v float64) bool {
	return v != 0 && !math.IsNaN(v)
}

func boolToFloat(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

type exprParser struct {
	tokens    []exprToken
	pos       int
	syms      *SymbolTable
	boundSet  map[int]bool
	freeSeen  map[int]bool
	freeSlots []int
}

func (p *exprParser) peek() exprToken {
	if p.pos >= len(p.tokens) {
		return exprToken{kind: tokEOF}
	}
	return p.tokens[p.pos]
}

func (p *exprParser) next() exprToken {
	tok := p.peek()
	if p.pos < len(p.tokens) {
		p.pos++
	}
	return tok
}

func (p *exprParser) markVarSlot(slot int) {
	if p.boundSet[slot] {
		return
	}
	if !p.freeSeen[slot] {
		p.freeSeen[slot] = true
		p.freeSlots = append(p.freeSlots, slot)
	}
}

// parseTernary := parseOr ( '?' parseTernary ':' parseTernary )?
func (p *exprParser) parseTernary() (exprNode, error) {
	cond, err := p.parseOr()
	if err != nil {
		return exprNode{}, err
	}
	if p.peek().kind != tokQuestion {
		return cond, nil
	}
	p.next() // consume '?'
	thenNode, err := p.parseTernary()
	if err != nil {
		return exprNode{}, err
	}
	if p.peek().kind != tokColon {
		return exprNode{}, fmt.Errorf("expected ':' in ternary expression at offset %d", p.peek().pos)
	}
	p.next() // consume ':'
	elseNode, err := p.parseTernary()
	if err != nil {
		return exprNode{}, err
	}
	if cond.isConst {
		if isTruthy(cond.val) {
			return thenNode, nil
		}
		return elseNode, nil
	}
	cFn, tFn, eFn := cond.fn, thenNode.fn, elseNode.fn
	return exprNode{
		fn: func(env *EvalEnv) float64 {
			if isTruthy(cFn(env)) {
				return tFn(env)
			}
			return eFn(env)
		},
	}, nil
}

func (p *exprParser) parseOr() (exprNode, error) {
	left, err := p.parseAnd()
	if err != nil {
		return exprNode{}, err
	}
	for p.peek().kind == tokOr {
		p.next()
		right, err := p.parseAnd()
		if err != nil {
			return exprNode{}, err
		}
		if left.isConst && right.isConst {
			left = constNode(boolToFloat(isTruthy(left.val) || isTruthy(right.val)))
			continue
		}
		lFn, rFn := left.fn, right.fn
		left = exprNode{
			fn: func(env *EvalEnv) float64 {
				if isTruthy(lFn(env)) {
					return 1
				}
				return boolToFloat(isTruthy(rFn(env)))
			},
		}
	}
	return left, nil
}

func (p *exprParser) parseAnd() (exprNode, error) {
	left, err := p.parseEquality()
	if err != nil {
		return exprNode{}, err
	}
	for p.peek().kind == tokAnd {
		p.next()
		right, err := p.parseEquality()
		if err != nil {
			return exprNode{}, err
		}
		if left.isConst && right.isConst {
			left = constNode(boolToFloat(isTruthy(left.val) && isTruthy(right.val)))
			continue
		}
		lFn, rFn := left.fn, right.fn
		left = exprNode{
			fn: func(env *EvalEnv) float64 {
				if !isTruthy(lFn(env)) {
					return 0
				}
				return boolToFloat(isTruthy(rFn(env)))
			},
		}
	}
	return left, nil
}

func (p *exprParser) parseEquality() (exprNode, error) {
	left, err := p.parseRelational()
	if err != nil {
		return exprNode{}, err
	}
	for p.peek().kind == tokEQ || p.peek().kind == tokNEQ {
		op := p.next().kind
		right, err := p.parseRelational()
		if err != nil {
			return exprNode{}, err
		}
		// Support Choice / Tabs string equality: mode == "AgX" or "AgX" != mode
		if (left.isVarRef && right.isStrLit) || (left.isStrLit && right.isVarRef) {
			slot := left.varSlot
			lit := right.strLit
			if left.isStrLit {
				slot = right.varSlot
				lit = left.strLit
			}
			isEq := op == tokEQ
			left = exprNode{
				fn: func(env *EvalEnv) float64 {
					var cur string
					if env != nil && slot >= 0 && slot < len(env.Strings) {
						cur = env.Strings[slot]
					}
					match := cur == lit
					if isEq {
						return boolToFloat(match)
					}
					return boolToFloat(!match)
				},
			}
			continue
		}
		if left.isStrLit && right.isStrLit {
			match := left.strLit == right.strLit
			if op == tokEQ {
				left = constNode(boolToFloat(match))
			} else {
				left = constNode(boolToFloat(!match))
			}
			continue
		}
		if left.isConst && right.isConst {
			if op == tokEQ {
				left = constNode(boolToFloat(left.val == right.val))
			} else {
				left = constNode(boolToFloat(left.val != right.val))
			}
			continue
		}
		lFn, rFn := left.fn, right.fn
		if op == tokEQ {
			left = exprNode{fn: func(env *EvalEnv) float64 { return boolToFloat(lFn(env) == rFn(env)) }}
		} else {
			left = exprNode{fn: func(env *EvalEnv) float64 { return boolToFloat(lFn(env) != rFn(env)) }}
		}
	}
	return left, nil
}

func (p *exprParser) parseRelational() (exprNode, error) {
	left, err := p.parseAdditive()
	if err != nil {
		return exprNode{}, err
	}
	for {
		k := p.peek().kind
		if k != tokLT && k != tokLTE && k != tokGT && k != tokGTE {
			break
		}
		p.next()
		right, err := p.parseAdditive()
		if err != nil {
			return exprNode{}, err
		}
		if left.isConst && right.isConst {
			switch k {
			case tokLT:
				left = constNode(boolToFloat(left.val < right.val))
			case tokLTE:
				left = constNode(boolToFloat(left.val <= right.val))
			case tokGT:
				left = constNode(boolToFloat(left.val > right.val))
			case tokGTE:
				left = constNode(boolToFloat(left.val >= right.val))
			}
			continue
		}
		lFn, rFn := left.fn, right.fn
		switch k {
		case tokLT:
			left = exprNode{fn: func(env *EvalEnv) float64 { return boolToFloat(lFn(env) < rFn(env)) }}
		case tokLTE:
			left = exprNode{fn: func(env *EvalEnv) float64 { return boolToFloat(lFn(env) <= rFn(env)) }}
		case tokGT:
			left = exprNode{fn: func(env *EvalEnv) float64 { return boolToFloat(lFn(env) > rFn(env)) }}
		case tokGTE:
			left = exprNode{fn: func(env *EvalEnv) float64 { return boolToFloat(lFn(env) >= rFn(env)) }}
		}
	}
	return left, nil
}

func (p *exprParser) parseAdditive() (exprNode, error) {
	left, err := p.parseMultiplicative()
	if err != nil {
		return exprNode{}, err
	}
	for p.peek().kind == tokPlus || p.peek().kind == tokMinus {
		op := p.next().kind
		right, err := p.parseMultiplicative()
		if err != nil {
			return exprNode{}, err
		}
		if left.isConst && right.isConst {
			if op == tokPlus {
				left = constNode(left.val + right.val)
			} else {
				left = constNode(left.val - right.val)
			}
			continue
		}
		lFn, rFn := left.fn, right.fn
		if op == tokPlus {
			left = exprNode{fn: func(env *EvalEnv) float64 { return lFn(env) + rFn(env) }}
		} else {
			left = exprNode{fn: func(env *EvalEnv) float64 { return lFn(env) - rFn(env) }}
		}
	}
	return left, nil
}

func (p *exprParser) parseMultiplicative() (exprNode, error) {
	left, err := p.parseUnary()
	if err != nil {
		return exprNode{}, err
	}
	for p.peek().kind == tokStar || p.peek().kind == tokSlash || p.peek().kind == tokPercent {
		op := p.next().kind
		right, err := p.parseUnary()
		if err != nil {
			return exprNode{}, err
		}
		if left.isConst && right.isConst {
			switch op {
			case tokStar:
				left = constNode(left.val * right.val)
			case tokSlash:
				left = constNode(left.val / right.val)
			case tokPercent:
				left = constNode(math.Mod(left.val, right.val))
			}
			continue
		}
		lFn, rFn := left.fn, right.fn
		switch op {
		case tokStar:
			left = exprNode{fn: func(env *EvalEnv) float64 { return lFn(env) * rFn(env) }}
		case tokSlash:
			left = exprNode{fn: func(env *EvalEnv) float64 { return lFn(env) / rFn(env) }}
		case tokPercent:
			left = exprNode{fn: func(env *EvalEnv) float64 { return math.Mod(lFn(env), rFn(env)) }}
		}
	}
	return left, nil
}

// parseUnary := ('+' | '-' | '!') parseUnary | parsePower
// Note: power binds tighter than unary minus so exp(-x^2) == exp(-(x^2)),
// while power's RHS calls parseUnary so 2^-3 == 2^(-3).
func (p *exprParser) parseUnary() (exprNode, error) {
	switch p.peek().kind {
	case tokPlus:
		p.next()
		return p.parseUnary()
	case tokMinus:
		p.next()
		sub, err := p.parseUnary()
		if err != nil {
			return exprNode{}, err
		}
		if sub.isConst {
			return constNode(-sub.val), nil
		}
		sFn := sub.fn
		return exprNode{fn: func(env *EvalEnv) float64 { return -sFn(env) }}, nil
	case tokBang:
		p.next()
		sub, err := p.parseUnary()
		if err != nil {
			return exprNode{}, err
		}
		if sub.isConst {
			return constNode(boolToFloat(!isTruthy(sub.val))), nil
		}
		sFn := sub.fn
		return exprNode{fn: func(env *EvalEnv) float64 { return boolToFloat(!isTruthy(sFn(env))) }}, nil
	default:
		return p.parsePower()
	}
}

func (p *exprParser) parsePower() (exprNode, error) {
	base, err := p.parsePrimary()
	if err != nil {
		return exprNode{}, err
	}
	if p.peek().kind != tokCaret {
		return base, nil
	}
	p.next() // consume '^' or '**'
	exp, err := p.parseUnary()
	if err != nil {
		return exprNode{}, err
	}
	if base.isConst && exp.isConst {
		return constNode(math.Pow(base.val, exp.val)), nil
	}
	// Fast paths for ^2 and ^3 inside inner curve loops (avoids libm math.Pow call!).
	if exp.isConst && exp.val == 2 {
		bFn := base.fn
		return exprNode{fn: func(env *EvalEnv) float64 { v := bFn(env); return v * v }}, nil
	}
	if exp.isConst && exp.val == 3 {
		bFn := base.fn
		return exprNode{fn: func(env *EvalEnv) float64 { v := bFn(env); return v * v * v }}, nil
	}
	bFn, eFn := base.fn, exp.fn
	return exprNode{fn: func(env *EvalEnv) float64 { return math.Pow(bFn(env), eFn(env)) }}, nil
}

func (p *exprParser) parsePrimary() (exprNode, error) {
	tok := p.peek()
	switch tok.kind {
	case tokNumber:
		p.next()
		return constNode(tok.num), nil

	case tokString:
		p.next()
		fVal := 0.0
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(tok.text), 64); err == nil {
			fVal = parsed
		}
		return exprNode{
			fn:       func(*EvalEnv) float64 { return fVal },
			isStrLit: true,
			strLit:   tok.text,
		}, nil

	case tokLParen:
		p.next()
		inner, err := p.parseTernary()
		if err != nil {
			return exprNode{}, err
		}
		if p.peek().kind != tokRParen {
			return exprNode{}, fmt.Errorf("expected ')' at offset %d", p.peek().pos)
		}
		p.next()
		return inner, nil

	case tokIdent:
		p.next()
		name := tok.text
		// Function call: ident(...)
		if p.peek().kind == tokLParen {
			return p.parseCall(name, tok.pos)
		}
		// Array indexing: ident[idxExpr] (for <Script> exported []float64 arrays)
		if p.peek().kind == tokLBracket {
			p.next() // '['
			idxNode, err := p.parseTernary()
			if err != nil {
				return exprNode{}, err
			}
			if p.peek().kind != tokRBracket {
				return exprNode{}, fmt.Errorf("expected ']' at offset %d", p.peek().pos)
			}
			p.next() // ']'
			slot := p.syms.Intern(name)
			p.markVarSlot(slot)
			idxFn := idxNode.fn
			return exprNode{
				fn: func(env *EvalEnv) float64 {
					if env == nil {
						return math.NaN()
					}
					var arr []float64
					if slot >= 0 && slot < len(env.ArraySlots) {
						arr = env.ArraySlots[slot]
					}
					if arr == nil && env.Arrays != nil {
						arr = env.Arrays[name]
					}
					if len(arr) == 0 {
						return math.NaN()
					}
					idxF := idxFn(env)
					if math.IsNaN(idxF) || math.IsInf(idxF, 0) {
						return math.NaN()
					}
					idxRound := math.Round(idxF)
					if idxRound < 0 || idxRound >= float64(len(arr)) {
						return math.NaN()
					}
					return arr[int(idxRound)]
				},
			}, nil
		}
		// Built-in constants (unless shadowed by an explicit declared control/<Let>/loop var!)
		if existingSlot, exists := p.syms.Lookup(name); !exists || (!p.syms.IsDeclared(existingSlot) && !p.boundSet[existingSlot]) {
			if cVal, isBuiltinConst := lookupBuiltinConstant(name); isBuiltinConst {
				return constNode(cVal), nil
			}
		}
		slot := p.syms.Intern(name)
		p.markVarSlot(slot)
		return exprNode{
			isVarRef: true,
			varSlot:  slot,
			varName:  name,
			fn: func(env *EvalEnv) float64 {
				if env == nil {
					return math.NaN()
				}
				if slot >= 0 && slot < len(env.Vars) {
					if env.Defined[slot] {
						return env.Vars[slot]
					}
				}
				if env.Fallback != nil {
					if v, ok := env.Fallback[name]; ok {
						return v
					}
				}
				return math.NaN()
			},
		}, nil

	default:
		return exprNode{}, fmt.Errorf("unexpected token %q at offset %d", tok.text, tok.pos)
	}
}

func lookupBuiltinConstant(name string) (float64, bool) {
	switch name {
	case "pi", "PI":
		return math.Pi, true
	case "tau", "TAU":
		return 2 * math.Pi, true
	case "e", "E":
		return math.E, true
	case "true", "TRUE":
		return 1, true
	case "false", "FALSE":
		return 0, true
	case "NaN":
		return math.NaN(), true
	case "Infinity", "inf", "INF":
		return math.Inf(1), true
	default:
		return 0, false
	}
}

func (p *exprParser) parseCall(rawName string, pos int) (exprNode, error) {
	p.next() // consume '('
	fnName := strings.ToLower(rawName)

	// Special bounded summation form: sum(k, lo, hi, bodyExpr)
	if fnName == "sum" {
		return p.parseSumCall(pos)
	}

	var args []exprNode
	if p.peek().kind != tokRParen {
		for {
			arg, err := p.parseTernary()
			if err != nil {
				return exprNode{}, err
			}
			args = append(args, arg)
			if p.peek().kind == tokComma {
				p.next()
				continue
			}
			break
		}
	}
	if p.peek().kind != tokRParen {
		return exprNode{}, fmt.Errorf("expected ')' closing %s(...) at offset %d", rawName, p.peek().pos)
	}
	p.next() // consume ')'

	allConst := true
	for _, a := range args {
		if !a.isConst {
			allConst = false
			break
		}
	}

	built, err := buildBuiltinCall(fnName, args, pos)
	if err != nil {
		return exprNode{}, err
	}
	if allConst {
		return constNode(built(nil)), nil
	}
	return exprNode{fn: built}, nil
}

func (p *exprParser) parseSumCall(pos int) (exprNode, error) {
	if p.peek().kind != tokIdent {
		return exprNode{}, fmt.Errorf("sum(k, lo, hi, body): first argument must be loop variable identifier at offset %d", p.peek().pos)
	}
	iterIdent := p.next().text
	if p.peek().kind != tokComma {
		return exprNode{}, fmt.Errorf("sum(%s, lo, hi, body): expected ',' after loop variable at offset %d", iterIdent, p.peek().pos)
	}
	p.next()

	loNode, err := p.parseTernary()
	if err != nil {
		return exprNode{}, err
	}
	if p.peek().kind != tokComma {
		return exprNode{}, fmt.Errorf("sum(%s, lo, hi, body): expected ',' after lower bound at offset %d", iterIdent, p.peek().pos)
	}
	p.next()

	hiNode, err := p.parseTernary()
	if err != nil {
		return exprNode{}, err
	}
	if p.peek().kind != tokComma {
		return exprNode{}, fmt.Errorf("sum(%s, lo, hi, body): expected ',' after upper bound at offset %d", iterIdent, p.peek().pos)
	}
	p.next()

	kSlot := p.syms.Intern(iterIdent)
	wasBound := p.boundSet[kSlot]
	p.boundSet[kSlot] = true
	bodyNode, err := p.parseTernary()
	if !wasBound {
		delete(p.boundSet, kSlot)
	}
	if err != nil {
		return exprNode{}, err
	}
	if p.peek().kind != tokRParen {
		return exprNode{}, fmt.Errorf("expected ')' closing sum(...) at offset %d", p.peek().pos)
	}
	p.next()
	_ = pos

	loFn, hiFn, bodyFn := loNode.fn, hiNode.fn, bodyNode.fn
	return exprNode{
		fn: func(env *EvalEnv) float64 {
			if env == nil {
				env = NewEvalEnv(p.syms)
			}
			loF := loFn(env)
			hiF := hiFn(env)
			if math.IsNaN(loF) || math.IsNaN(hiF) || math.IsInf(loF, 0) || math.IsInf(hiF, 0) {
				return math.NaN()
			}
			loRound := math.Round(loF)
			hiRound := math.Round(hiF)
			if hiRound < loRound {
				return 0
			}
			span := hiRound - loRound
			if span < 0 {
				return 0
			}
			steps := MaxSumIterations
			if span < float64(MaxSumIterations-1) {
				steps = int(span) + 1
			}
			var prevVal float64
			var prevDef bool
			hasSlot := kSlot >= 0 && kSlot < len(env.Vars)
			if hasSlot {
				prevVal = env.Vars[kSlot]
				prevDef = env.Defined[kSlot]
				env.Defined[kSlot] = true
			}
			acc := 0.0
			for step := 0; step < steps; step++ {
				kVal := loRound + float64(step)
				if hasSlot {
					env.Vars[kSlot] = kVal
				} else {
					if env.Fallback == nil {
						env.Fallback = make(map[string]float64)
					}
					env.Fallback[iterIdent] = kVal
				}
				acc += bodyFn(env)
			}
			if hasSlot {
				env.Vars[kSlot] = prevVal
				env.Defined[kSlot] = prevDef
			}
			return acc
		},
	}, nil
}

func buildBuiltinCall(name string, args []exprNode, pos int) (ExprFunc, error) {
	needArgs := func(n int) error {
		if len(args) != n {
			return fmt.Errorf("%s() expects %d argument(s), got %d at offset %d", name, n, len(args), pos)
		}
		return nil
	}
	unary := func(op func(float64) float64) (ExprFunc, error) {
		if err := needArgs(1); err != nil {
			return nil, err
		}
		a := args[0].fn
		return func(env *EvalEnv) float64 { return op(a(env)) }, nil
	}
	binary := func(op func(float64, float64) float64) (ExprFunc, error) {
		if err := needArgs(2); err != nil {
			return nil, err
		}
		a, b := args[0].fn, args[1].fn
		return func(env *EvalEnv) float64 { return op(a(env), b(env)) }, nil
	}

	switch name {
	case "sin":
		return unary(math.Sin)
	case "cos":
		return unary(math.Cos)
	case "tan":
		return unary(math.Tan)
	case "asin":
		return unary(math.Asin)
	case "acos":
		return unary(math.Acos)
	case "atan":
		return unary(math.Atan)
	case "atan2":
		return binary(math.Atan2)
	case "sinh":
		return unary(math.Sinh)
	case "cosh":
		return unary(math.Cosh)
	case "tanh":
		return unary(math.Tanh)
	case "asinh":
		return unary(math.Asinh)
	case "acosh":
		return unary(math.Acosh)
	case "atanh":
		return unary(math.Atanh)
	case "exp":
		return unary(math.Exp)
	case "ln":
		return unary(math.Log)
	case "log10":
		return unary(math.Log10)
	case "log2":
		return unary(math.Log2)
	case "log":
		// Treat log(x) as ln(x) and log(x, base) as ln(x)/ln(base)!
		if len(args) == 1 {
			a := args[0].fn
			return func(env *EvalEnv) float64 { return math.Log(a(env)) }, nil
		}
		if len(args) == 2 {
			a, b := args[0].fn, args[1].fn
			return func(env *EvalEnv) float64 { return math.Log(a(env)) / math.Log(b(env)) }, nil
		}
		return nil, fmt.Errorf("log() expects 1 or 2 arguments, got %d at offset %d", len(args), pos)
	case "sqrt":
		return unary(math.Sqrt)
	case "cbrt":
		return unary(math.Cbrt)
	case "abs":
		return unary(math.Abs)
	case "floor":
		return unary(math.Floor)
	case "ceil":
		return unary(math.Ceil)
	case "trunc":
		return unary(math.Trunc)
	case "round":
		if len(args) == 1 {
			a := args[0].fn
			return func(env *EvalEnv) float64 { return math.Round(a(env)) }, nil
		}
		if len(args) == 2 {
			a, d := args[0].fn, args[1].fn
			return func(env *EvalEnv) float64 {
				dRound := math.Round(d(env))
				if math.IsNaN(dRound) || math.IsInf(dRound, 0) || dRound < -308 || dRound > 308 {
					return math.Round(a(env))
				}
				scale := math.Pow10(int(dRound))
				if scale == 0 || math.IsInf(scale, 0) || math.IsNaN(scale) {
					return math.Round(a(env))
				}
				return math.Round(a(env)*scale) / scale
			}, nil
		}
		return nil, fmt.Errorf("round() expects 1 or 2 arguments, got %d at offset %d", len(args), pos)
	case "sign":
		return unary(func(x float64) float64 {
			if math.IsNaN(x) {
				return math.NaN()
			}
			if x > 0 {
				return 1
			}
			if x < 0 {
				return -1
			}
			return 0
		})
	case "pow":
		return binary(math.Pow)
	case "mod":
		return binary(math.Mod)
	case "min":
		if len(args) == 0 {
			return nil, fmt.Errorf("min() expects at least 1 argument at offset %d", pos)
		}
		if len(args) == 2 {
			return binary(math.Min)
		}
		fns := extractFns(args)
		return func(env *EvalEnv) float64 {
			m := fns[0](env)
			for i := 1; i < len(fns); i++ {
				m = math.Min(m, fns[i](env))
			}
			return m
		}, nil
	case "max":
		if len(args) == 0 {
			return nil, fmt.Errorf("max() expects at least 1 argument at offset %d", pos)
		}
		if len(args) == 2 {
			return binary(math.Max)
		}
		fns := extractFns(args)
		return func(env *EvalEnv) float64 {
			m := fns[0](env)
			for i := 1; i < len(fns); i++ {
				m = math.Max(m, fns[i](env))
			}
			return m
		}, nil
	case "clamp":
		if err := needArgs(3); err != nil {
			return nil, err
		}
		xFn, loFn, hiFn := args[0].fn, args[1].fn, args[2].fn
		return func(env *EvalEnv) float64 {
			x, lo, hi := xFn(env), loFn(env), hiFn(env)
			if math.IsNaN(x) || math.IsNaN(lo) || math.IsNaN(hi) {
				return math.NaN()
			}
			if lo > hi {
				lo, hi = hi, lo
			}
			if x < lo {
				return lo
			}
			if x > hi {
				return hi
			}
			return x
		}, nil
	case "hypot":
		if len(args) == 0 {
			return nil, fmt.Errorf("hypot() expects at least 1 argument at offset %d", pos)
		}
		if len(args) == 2 {
			return binary(math.Hypot)
		}
		fns := extractFns(args)
		return func(env *EvalEnv) float64 {
			sumSq := 0.0
			for _, fn := range fns {
				v := fn(env)
				sumSq += v * v
			}
			return math.Sqrt(sumSq)
		}, nil
	case "deg":
		return unary(func(rad float64) float64 { return rad * (180.0 / math.Pi) })
	case "rad":
		return unary(func(deg float64) float64 { return deg * (math.Pi / 180.0) })
	case "erf":
		return unary(math.Erf)
	case "erfc":
		return unary(math.Erfc)
	case "gamma":
		return unary(math.Gamma)
	case "sinc":
		return unary(func(x float64) float64 {
			if x == 0 {
				return 1
			}
			return math.Sin(x) / x
		})
	case "lerp":
		if err := needArgs(3); err != nil {
			return nil, err
		}
		aFn, bFn, tFn := args[0].fn, args[1].fn, args[2].fn
		return func(env *EvalEnv) float64 {
			a, b, t := aFn(env), bFn(env), tFn(env)
			return a + (b-a)*t
		}, nil
	case "step":
		return binary(func(edge, x float64) float64 {
			if math.IsNaN(edge) || math.IsNaN(x) {
				return math.NaN()
			}
			if x < edge {
				return 0
			}
			return 1
		})
	case "smoothstep":
		if err := needArgs(3); err != nil {
			return nil, err
		}
		e0Fn, e1Fn, xFn := args[0].fn, args[1].fn, args[2].fn
		return func(env *EvalEnv) float64 {
			e0, e1, x := e0Fn(env), e1Fn(env), xFn(env)
			if e1 == e0 {
				return math.NaN()
			}
			t := (x - e0) / (e1 - e0)
			if t < 0 {
				t = 0
			} else if t > 1 {
				t = 1
			}
			return t * t * (3 - 2*t)
		}, nil
	default:
		return nil, fmt.Errorf("unknown function %q at offset %d", name, pos)
	}
}

func extractFns(nodes []exprNode) []ExprFunc {
	out := make([]ExprFunc, len(nodes))
	for i := range nodes {
		out[i] = nodes[i].fn
	}
	return out
}
