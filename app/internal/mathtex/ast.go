// Package mathtex parses TeX mathematical formulas, lays them out using a
// pure-Go box-and-glue typesetting engine, and renders them onto a MyGo
// *ui.Painter or embeds them in MyGo Markdown views.
package mathtex

// AtomClass classifies math atoms for Knuth-style inter-atom spacing.
type AtomClass uint8

const (
	AtomOrd AtomClass = iota
	AtomOp
	AtomBin
	AtomRel
	AtomOpen
	AtomClose
	AtomPunct
	AtomInner
	AtomNone
)

// FontVariant selects the mathematical or text alphabet style.
type FontVariant uint8

const (
	FontDefault FontVariant = iota
	FontRoman
	FontItalic
	FontBold
	FontBlackboard
	FontCal
	FontFraktur
	FontMono
	FontText
	FontTextBold
	FontTextItalic
)

// LimitMode controls placement of subscripts and superscripts on operators.
type LimitMode uint8

const (
	LimitAuto LimitMode = iota
	LimitAboveBelow
	LimitSide
)

// FracStyle controls fraction sizing relative to surrounding math style.
type FracStyle uint8

const (
	FracAuto FracStyle = iota
	FracDisplay
	FracText
)

// AccentKind identifies mathematical accent decorations placed over or under a base.
type AccentKind uint8

const (
	AccentDot AccentKind = iota + 1
	AccentDDot
	AccentVec
	AccentHat
	AccentWideHat
	AccentBar
	AccentOverline
	AccentUnderline
	AccentTilde
	AccentWideTilde
)

// NodeKind identifies the syntactic construct represented by an AST Node.
type NodeKind uint8

const (
	NodeRow NodeKind = iota
	NodeSymbol
	NodeSpace
	NodeFrac
	NodeScripts
	NodeSqrt
	NodeAccent
	NodeDelim
	NodeMatrix
	NodeFont
	NodeStyleSwitch
	NodePhantom
	NodeStack
	NodeBrace
)

// Node is a node in the parsed TeX mathematical syntax tree.
type Node struct {
	Kind NodeKind

	// Text holds the glyph(s) for NodeSymbol or the environment name for NodeMatrix.
	Text  string
	Class AtomClass
	Font  FontVariant

	// Operator layout hints for NodeSymbol.
	BigOp           bool
	Integral        bool
	LimitsInDisplay bool
	ForceUpright    bool

	// Explicit horizontal spacing in em units (NodeSpace) or fixed delimiter scale (\big..\Bigg).
	SpaceEm    float32
	DelimScale float32
	IsMiddle   bool

	// Children of a horizontal sequence (NodeRow).
	Children []*Node

	// Fraction / binomial fields (NodeFrac).
	Num        *Node
	Den        *Node
	HasBar     bool
	FracMode   FracStyle
	LeftDelim  string
	RightDelim string

	// Scripts, accents, font wrappers, delim body, phantom, and stack (oversets/undersets).
	Base   *Node
	Sub    *Node
	Sup    *Node
	Limits LimitMode

	// Radical fields (NodeSqrt).
	Degree   *Node
	Radicand *Node

	// Accent kind (NodeAccent).
	Accent AccentKind

	// Brace side (NodeBrace): true for \overbrace, false for \underbrace.
	BraceOver bool

	// Environment grid cells [row][col] (NodeMatrix).
	Rows [][]*Node

	// Style switch (\displaystyle vs \textstyle).
	DisplaySwitch bool
}
