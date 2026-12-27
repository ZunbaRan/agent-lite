package shell

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"

	"agentlite/internal/mathtex"
	"agentlite/internal/theme"
)

// normalizeDigitLeadingInlineMath rewrites unambiguous single-line TeX math
// spans that start with an ASCII digit (e.g. `$1\cdot\sin\theta$`, `$39.1\%$`,
// `$2\pi/\omega$`, `$1$`) into `\(...\)` outside fenced code blocks and inline
// backticks. MyGo's ExtDollarMath deliberately skips opening `$` followed by a
// digit to avoid matching `$100 ... $200` prose currency; this helper preserves
// all prose currency (`$100 to $200`, `$100/$200`) and exact line counts while
// letting LLM digit-leading formulas render cleanly via ExtMath.
func normalizeDigitLeadingInlineMath(md string) string {
	if !strings.ContainsRune(md, '$') {
		return md
	}
	lines := strings.Split(md, "\n")
	inFence := false
	changed := false
	for li, line := range lines {
		trim := strings.TrimSpace(line)
		if !inFence {
			if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
				inFence = true
				continue
			}
		} else {
			if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
				inFence = false
			}
			continue
		}
		if !strings.ContainsRune(line, '$') {
			continue
		}
		rewritten, ok := normalizeDigitMathInLine(line)
		if ok {
			lines[li] = rewritten
			changed = true
		}
	}
	if !changed {
		return md
	}
	return strings.Join(lines, "\n")
}

func normalizeDigitMathInLine(line string) (string, bool) {
	var b strings.Builder
	changed := false
	n := len(line)
	i := 0
	for i < n {
		ch := line[i]
		// Preserve inline backtick code spans verbatim.
		if ch == '`' {
			ticks := 1
			for i+ticks < n && line[i+ticks] == '`' {
				ticks++
			}
			end := strings.Index(line[i+ticks:], line[i:i+ticks])
			if end >= 0 {
				spanEnd := i + ticks + end + ticks
				b.WriteString(line[i:spanEnd])
				i = spanEnd
				continue
			}
			b.WriteString(line[i : i+ticks])
			i += ticks
			continue
		}
		// Preserve escaped \$ and display $$...$$ verbatim.
		if ch == '\\' && i+1 < n && line[i+1] == '$' {
			b.WriteString(`\$`)
			i += 2
			continue
		}
		if ch == '$' && i+1 < n && line[i+1] == '$' {
			end := strings.Index(line[i+2:], "$$")
			if end >= 0 {
				spanEnd := i + 2 + end + 2
				b.WriteString(line[i:spanEnd])
				i = spanEnd
				continue
			}
			b.WriteString("$$")
			i += 2
			continue
		}
		if ch == '$' && i+1 < n {
			// Find matching single closing '$' on this line.
			closeIdx := -1
			for j := i + 1; j < n; j++ {
				if line[j] == '\\' && j+1 < n {
					j++
					continue
				}
				if line[j] == '$' {
					if j+1 < n && line[j+1] == '$' {
						break
					}
					closeIdx = j
					break
				}
			}
			if closeIdx > i+1 {
				inner := line[i+1 : closeIdx]
				startsDigit := inner[0] >= '0' && inner[0] <= '9'
				endsSpace := inner[len(inner)-1] == ' ' || inner[len(inner)-1] == '\t'
				followedByDigit := closeIdx+1 < n && line[closeIdx+1] >= '0' && line[closeIdx+1] <= '9'
				if startsDigit && !endsSpace && !followedByDigit && looksLikeTeXFormula(inner) {
					b.WriteString(`\(`)
					b.WriteString(inner)
					b.WriteString(`\)`)
					changed = true
					i = closeIdx + 1
					continue
				}
				// Valid standard $...$ span: advance past its closing '$' so we don't mispair its closing '$' with a later '$'.
				if inner[0] != ' ' && inner[0] != '\t' && !endsSpace && !followedByDigit {
					b.WriteString(line[i : closeIdx+1])
					i = closeIdx + 1
					continue
				}
			}
		}
		b.WriteByte(ch)
		i++
	}
	return b.String(), changed
}

func looksLikeTeXFormula(inner string) bool {
	if strings.ContainsAny(inner, `\^_=<>{}`) ||
		strings.Contains(inner, "±") ||
		strings.Contains(inner, "×") ||
		strings.Contains(inner, "÷") ||
		strings.Contains(inner, "·") {
		return true
	}
	// Pure compact numeric literal like $1$, $0$, $3.14$ with no prose whitespace.
	if !strings.ContainsAny(inner, " \t") && len(inner) <= 12 {
		allNum := true
		for i := 0; i < len(inner); i++ {
			c := inner[i]
			if !((c >= '0' && c <= '9') || c == '.' || c == '-' || c == '+' || c == '/') {
				allNum = false
				break
			}
		}
		if allNum {
			return true
		}
	}
	return false
}

// cloneMarkdownOptions creates a safe shallow copy of base without copying any
// unexported sync fields inside markdown.Options, cloning the Code map so
// callers can register per-message or per-workspace fence/math handlers cleanly.
func cloneMarkdownOptions(base *markdown.Options) *markdown.Options {
	if base == nil {
		return &markdown.Options{}
	}
	var codeCopy map[string]func(*markdown.CodeBlockView)
	if len(base.Code) > 0 {
		codeCopy = make(map[string]func(*markdown.CodeBlockView), len(base.Code)+2)
		for k, v := range base.Code {
			codeCopy[k] = v
		}
	}
	return &markdown.Options{
		Theme:          base.Theme,
		Extensions:     base.Extensions,
		OnLink:         base.OnLink,
		LinkMenu:       base.LinkMenu,
		Preview:        base.Preview,
		LinkIcon:       base.LinkIcon,
		LinkColor:      base.LinkColor,
		OnTask:         base.OnTask,
		Resolve:        base.Resolve,
		CodeLink:       base.CodeLink,
		Anchor:         base.Anchor,
		AnchorBlock:    base.AnchorBlock,
		LoadImage:      base.LoadImage,
		CodeBlock:      base.CodeBlock,
		Code:           codeCopy,
		WrapCode:       base.WrapCode,
		Math:           base.Math,
		InlineMath:     base.InlineMath,
		HTML:           base.HTML,
		Block:          base.Block,
		Reveal:         base.Reveal,
		ShareSelection: base.ShareSelection,
	}
}

// configureMarkdownMath enables CommonMark math parsing ($...$ and $$...$$)
// and wires Agent Lite's pure-Go mathtex 120Hz Painter engine onto opts.
func (s *Shell) configureMarkdownMath(opts *markdown.Options) {
	if opts == nil {
		return
	}
	if opts.Extensions == 0 {
		opts.Extensions = parser.Default
	}
	opts.Extensions |= parser.ExtMath | parser.ExtDollarMath

	opts.InlineMath = func(tex string, size float32) (markdown.InlineObject, bool) {
		return mathtex.InlineObject(tex, size, func() style.Color {
			return theme.Ink
		})
	}
	opts.Math = func(tex string) {
		s.renderDisplayMathBlock(tex, nil)
	}
}

// configureReadexFormulaClick returns a shallow copy of base where clicking any
// display math block invokes onFormulaClick(tex) (used in Readex's reading pane
// to spawn a floating follow-up card anchored to that equation).
func (s *Shell) configureReadexFormulaClick(base *markdown.Options, onFormulaClick func(tex string)) *markdown.Options {
	opts := cloneMarkdownOptions(base)
	s.configureMarkdownMath(opts)
	if onFormulaClick != nil {
		opts.Math = func(tex string) {
			s.renderDisplayMathBlock(tex, onFormulaClick)
		}
	}
	return opts
}

func (s *Shell) renderDisplayMathBlock(tex string, onClick func(tex string)) {
	fontSize := float32(15.5)
	ui.ScrollView().Style(style.Width(style.Fill)).Children(func() {
		mathtex.BlockElement(tex, fontSize, theme.Ink, onClick)
	})
}
