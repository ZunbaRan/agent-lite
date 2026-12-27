package shell

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"

	"agentlite/internal/mathtex"
	"agentlite/internal/theme"
)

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
	opts.Extensions |= parser.ExtMath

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
