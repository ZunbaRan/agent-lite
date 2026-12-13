package quick

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	rePercentOf = regexp.MustCompile(`(?i)^\s*([\d.,]+)\s*%\s*(?:of|的)\s*([\d.,]+)\s*$`)
	reAsPercent = regexp.MustCompile(`(?i)^\s*(.+?)\s*(?:as\s+a?\s*percent(?:age)?|in\s+percent(?:age)?|as\s*%|in\s*%|百分比|占多少%|是多少%)\s*$`)
	reMathChars = regexp.MustCompile(`^[\d\s.,+\-*/×÷x^()%]+$|^[\d\s.,+\-*/×÷x^()%]*(sqrt)[\d\s.,+\-*/×÷x^()%]*$`)
	reHasOp     = regexp.MustCompile(`[\d)]\s*[+\-*/×÷x^%]|sqrt|\)\s*\(`)
	reThousands = regexp.MustCompile(`(\d),(\d{3})`)
	rePlusPct   = regexp.MustCompile(`^(.+?)\s*([+\-])\s*([\d.]+)\s*%$`)
)

func askMath(q string, _ time.Time) (Answer, bool) {
	if m := reAsPercent.FindStringSubmatch(q); m != nil {
		inner := strings.TrimSpace(m[1])
		if v, err := Eval(inner); err == nil {
			pct := math.Round(v*10000) / 100 // 2 decimal places
			txt := FormatNumber(pct) + "%"
			return Answer{Kind: Math, Text: txt, Copy: plainNumber(pct) + "%"}, true
		}
	}
	if m := rePercentOf.FindStringSubmatch(q); m != nil {
		p, err1 := parseNum(m[1])
		v, err2 := parseNum(m[2])
		if err1 != nil || err2 != nil {
			return Answer{}, false
		}
		r := p / 100 * v
		return Answer{Kind: Math, Text: FormatNumber(r), Copy: plainNumber(r)}, true
	}
	s := strings.ToLower(q)
	if !reMathChars.MatchString(s) || !reHasOp.MatchString(s) {
		return Answer{}, false
	}
	// "340 + 15%" means 340 plus 15% of 340, and chained "100 + 10% + 20%"
	// applies each percentage step sequentially: (100 * 1.1) * 1.2 = 132.
	if v, ok, err := evalChainedPlusPct(s); ok {
		if err != nil {
			return Answer{}, false
		}
		return Answer{Kind: Math, Text: FormatNumber(v), Copy: plainNumber(v)}, true
	}
	v, err := Eval(s)
	if err != nil {
		return Answer{}, false
	}
	return Answer{Kind: Math, Text: FormatNumber(v), Copy: plainNumber(v)}, true
}

func evalChainedPlusPct(s string) (float64, bool, error) {
	m := rePlusPct.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, false, nil
	}
	lhs := strings.TrimSpace(m[1])
	var base float64
	if b, ok, err := evalChainedPlusPct(lhs); ok {
		if err != nil {
			return 0, true, err
		}
		base = b
	} else {
		var err error
		base, err = Eval(lhs)
		if err != nil {
			return 0, true, err
		}
	}
	p, err := strconv.ParseFloat(m[3], 64)
	if err != nil {
		return 0, true, err
	}
	if m[2] == "-" {
		return base * (1 - p/100), true, nil
	}
	return base * (1 + p/100), true, nil
}

func parseNum(s string) (float64, error) {
	return strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
}

// Eval evaluates an arithmetic expression: + - * / ^ (or ** and ×÷x),
// parentheses, unary minus, a trailing % on a number (divides by 100), and
// sqrt(…).
func Eval(expr string) (float64, error) {
	s := strings.ToLower(expr)
	s = reThousands.ReplaceAllString(s, "$1$2")
	s = reThousands.ReplaceAllString(s, "$1$2")
	s = strings.NewReplacer("×", "*", "÷", "/", "**", "^", "x", "*").Replace(s)
	p := &parser{s: s}
	v, err := p.expr()
	if err != nil {
		return 0, err
	}
	p.space()
	if p.i < len(p.s) {
		return 0, fmt.Errorf("unexpected %q", p.s[p.i:])
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("no finite result")
	}
	return v, nil
}

type parser struct {
	s string
	i int
}

func (p *parser) space() {
	for p.i < len(p.s) && p.s[p.i] == ' ' {
		p.i++
	}
}

func (p *parser) peek() byte {
	p.space()
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}

func (p *parser) expr() (float64, error) {
	v, err := p.term()
	if err != nil {
		return 0, err
	}
	for {
		switch p.peek() {
		case '+':
			p.i++
			r, err := p.term()
			if err != nil {
				return 0, err
			}
			v += r
		case '-':
			p.i++
			r, err := p.term()
			if err != nil {
				return 0, err
			}
			v -= r
		default:
			return v, nil
		}
	}
}

func (p *parser) term() (float64, error) {
	v, err := p.unary()
	if err != nil {
		return 0, err
	}
	for {
		switch p.peek() {
		case '*':
			p.i++
			r, err := p.unary()
			if err != nil {
				return 0, err
			}
			v *= r
		case '/':
			p.i++
			r, err := p.unary()
			if err != nil {
				return 0, err
			}
			if r == 0 {
				return 0, fmt.Errorf("division by zero")
			}
			v /= r
		case '(':
			r, err := p.unary() // 2(3+4)
			if err != nil {
				return 0, err
			}
			v *= r
		default:
			return v, nil
		}
	}
}

func (p *parser) unary() (float64, error) {
	switch p.peek() {
	case '-':
		p.i++
		v, err := p.unary()
		return -v, err
	case '+':
		p.i++
		return p.unary()
	}
	return p.power()
}

func (p *parser) power() (float64, error) {
	b, err := p.atom()
	if err != nil {
		return 0, err
	}
	if p.peek() == '^' {
		p.i++
		e, err := p.unary() // right associative, supports 2^-3 while -2^2 = -(2^2)
		if err != nil {
			return 0, err
		}
		return math.Pow(b, e), nil
	}
	return b, nil
}

func (p *parser) atom() (float64, error) {
	c := p.peek()
	var v float64
	switch {
	case c == '(':
		p.i++
		var err error
		v, err = p.expr()
		if err != nil {
			return 0, err
		}
		if p.peek() != ')' {
			return 0, fmt.Errorf("missing )")
		}
		p.i++
	case strings.HasPrefix(p.s[p.i:], "sqrt"):
		p.i += 4
		a, err := p.atom()
		if err != nil {
			return 0, err
		}
		if a < 0 {
			return 0, fmt.Errorf("sqrt of a negative number")
		}
		v = math.Sqrt(a)
	case c >= '0' && c <= '9' || c == '.':
		j := p.i
		for j < len(p.s) && (p.s[j] >= '0' && p.s[j] <= '9' || p.s[j] == '.') {
			j++
		}
		f, err := strconv.ParseFloat(p.s[p.i:j], 64)
		if err != nil {
			return 0, err
		}
		p.i = j
		v = f
	default:
		if c == 0 {
			return 0, fmt.Errorf("unexpected end")
		}
		return 0, fmt.Errorf("unexpected %q", string(c))
	}
	if p.peek() == '%' {
		p.i++
		v /= 100
	}
	return v, nil
}

// FormatNumber writes a number for people: thousands separators, at most
// 10 significant decimals, no trailing zeros.
func FormatNumber(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return group(strconv.FormatFloat(v, 'f', 0, 64))
	}
	if math.Abs(v) >= 1e15 || math.Abs(v) < 1e-6 {
		return strconv.FormatFloat(v, 'g', 10, 64)
	}
	s := strconv.FormatFloat(v, 'f', 10, 64)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	intPart, frac, _ := strings.Cut(s, ".")
	if len(frac) > 6 {
		// round to 6 decimals for display
		s = strconv.FormatFloat(v, 'f', 6, 64)
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
		intPart, frac, _ = strings.Cut(s, ".")
	}
	if frac == "" {
		return group(intPart)
	}
	return group(intPart) + "." + frac
}

func plainNumber(v float64) string {
	return strings.ReplaceAll(FormatNumber(v), ",", "")
}

func group(s string) string {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}
