// Package uilab implements the pure-Go fault-tolerant streaming Intelligent UI
// and Readex <Lab> parser, expression closure compiler, sandboxed Goja <Script>
// evaluator, external state Registry, [view_state] wire codec, and plain-text
// fallback renderer.
package uilab

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	// MaxInputBytes caps raw <Lab> source length at 32 KiB.
	MaxInputBytes = 32 * 1024
	// MaxTotalSamples caps total evaluated curve/mesh/3D points per Lab evaluation.
	MaxTotalSamples = 200_000
	// MaxSumIterations caps bounded sum(k, lo, hi, body) iterations.
	MaxSumIterations = 1_000
	// MaxScriptArrayLen caps []float64 arrays exported back from <Script>.
	MaxScriptArrayLen = 4_096
)

// ValueKind identifies the active variant of a Value union.
type ValueKind uint8

const (
	KindNumber ValueKind = iota
	KindString
	KindBool
)

func (k ValueKind) String() string {
	switch k {
	case KindNumber:
		return "number"
	case KindString:
		return "string"
	case KindBool:
		return "bool"
	default:
		return "unknown"
	}
}

// Value is a tagged scalar union (number, string, or bool) used for interactive
// control state across the compiler, Registry, wire codec, and UI layers.
type Value struct {
	Kind ValueKind
	Num  float64
	Str  string
	Bool bool
}

// NumberValue constructs a numeric Value.
func NumberValue(v float64) Value {
	if v == 0 {
		v = 0 // clear -0.0 sign bit
	}
	return Value{Kind: KindNumber, Num: v}
}

// StringValue constructs a string Value.
func StringValue(s string) Value {
	return Value{Kind: KindString, Str: s}
}

// BoolValue constructs a boolean Value.
func BoolValue(b bool) Value {
	return Value{Kind: KindBool, Bool: b}
}

// AsFloat converts Value to a float64 (true -> 1, false -> 0, numeric string -> parsed float or 0).
func (v Value) AsFloat() float64 {
	switch v.Kind {
	case KindNumber:
		return v.Num
	case KindBool:
		if v.Bool {
			return 1
		}
		return 0
	case KindString:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v.Str), 64); err == nil {
			return f
		}
		return 0
	default:
		return 0
	}
}

// AsString formats Value as a clean human-readable string.
func (v Value) AsString() string {
	switch v.Kind {
	case KindString:
		return v.Str
	case KindBool:
		if v.Bool {
			return "true"
		}
		return "false"
	case KindNumber:
		return FormatScalar(v.Num)
	default:
		return ""
	}
}

// AsBool converts Value to a boolean.
func (v Value) AsBool() bool {
	switch v.Kind {
	case KindBool:
		return v.Bool
	case KindNumber:
		return v.Num != 0 && !math.IsNaN(v.Num)
	case KindString:
		return parseLooseBool(v.Str, false)
	default:
		return false
	}
}

// Equal reports whether v and other have the same kind and value.
func (v Value) Equal(other Value) bool {
	if v.Kind != other.Kind {
		return false
	}
	switch v.Kind {
	case KindNumber:
		if math.IsNaN(v.Num) && math.IsNaN(other.Num) {
			return true
		}
		return v.Num == other.Num
	case KindString:
		return v.Str == other.Str
	case KindBool:
		return v.Bool == other.Bool
	default:
		return true
	}
}

// MarshalJSON encodes Value directly as a JSON number, string, or boolean.
func (v Value) MarshalJSON() ([]byte, error) {
	switch v.Kind {
	case KindString:
		return json.Marshal(v.Str)
	case KindBool:
		return json.Marshal(v.Bool)
	case KindNumber:
		if math.IsNaN(v.Num) || math.IsInf(v.Num, 0) {
			return []byte("null"), nil
		}
		n := v.Num
		if n == 0 {
			n = 0
		}
		return json.Marshal(n)
	default:
		return []byte("null"), nil
	}
}

// UnmarshalJSON decodes a JSON number, string, boolean, null, or tagged object into Value.
func (v *Value) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*v = NumberValue(0)
		return nil
	}
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*v = StringValue(s)
		return nil
	case 't', 'f':
		var b bool
		if err := json.Unmarshal(trimmed, &b); err != nil {
			return err
		}
		*v = BoolValue(b)
		return nil
	case '{':
		var obj struct {
			Kind string  `json:"kind"`
			Num  float64 `json:"num"`
			Str  string  `json:"str"`
			Bool bool    `json:"bool"`
		}
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return err
		}
		switch strings.ToLower(obj.Kind) {
		case "string":
			*v = StringValue(obj.Str)
		case "bool", "boolean":
			*v = BoolValue(obj.Bool)
		default:
			*v = NumberValue(obj.Num)
		}
		return nil
	default:
		var num float64
		if err := json.Unmarshal(trimmed, &num); err != nil {
			return fmt.Errorf("uilab.Value: unsupported JSON token %q: %w", string(trimmed), err)
		}
		*v = NumberValue(num)
		return nil
	}
}

// FormatScalar formats a float64 cleanly without IEEE-754 noise or "-0".
func FormatScalar(v float64) string {
	if math.IsNaN(v) {
		return "NaN"
	}
	if math.IsInf(v, 1) {
		return "+Inf"
	}
	if math.IsInf(v, -1) {
		return "-Inf"
	}
	if v == 0 {
		return "0"
	}
	return strconv.FormatFloat(v, 'g', 10, 64)
}

// FormatDigits formats v with fixed decimal digits (or clean scalar when digits < 0).
func FormatDigits(v float64, digits int) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "—"
	}
	if digits < 0 {
		return FormatScalar(v)
	}
	if digits > 12 {
		digits = 12
	}
	// Avoid "-0.00" when v rounds to zero at the requested precision.
	scale := math.Pow10(digits)
	if math.Round(v*scale) == 0 {
		v = 0
	}
	return strconv.FormatFloat(v, 'f', digits, 64)
}

// NormalizeTone maps tone aliases into canonical semantic tones:
// "primary", "ok", "warn", "danger", "neutral", or "muted".
func NormalizeTone(raw, fallback string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "":
		return fallback
	case "primary", "accent", "blue", "iris", "teal", "cyan", "indigo", "sky":
		return "primary"
	case "ok", "success", "good", "positive", "green", "moss", "emerald", "mint":
		return "ok"
	case "warn", "warning", "caution", "amber", "yellow", "orange", "ochre", "gold":
		return "warn"
	case "danger", "error", "critical", "bad", "negative", "red", "rose", "terracotta", "crimson":
		return "danger"
	case "muted", "dim", "subtle", "secondary", "faint":
		return "muted"
	case "neutral", "default", "slate", "gray", "grey":
		return "neutral"
	default:
		if fallback != "" {
			return fallback
		}
		return "neutral"
	}
}

func parseLooseBool(raw string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "on", "y":
		return true
	case "false", "0", "no", "off", "n":
		return false
	default:
		return def
	}
}

// Severity classifies non-fatal parser, compiler, and runtime diagnostics.
type Severity string

const (
	SeverityWarning Severity = "warning"
	SeverityError   Severity = "error"
)

// Diagnostic reports a non-fatal syntax, binding, or evaluation issue.
type Diagnostic struct {
	Severity Severity `json:"severity"`
	Tag      string   `json:"tag,omitempty"`
	Attr     string   `json:"attr,omitempty"`
	Message  string   `json:"message"`
	Offset   int      `json:"offset,omitempty"`
}

// NodeKind discriminates AST layout nodes inside LabSpec, RowSpec, and TabSpec.
type NodeKind uint8

const (
	NodeRow NodeKind = iota + 1
	NodeTabs
	NodeControl
	NodePreset
	NodeLet
	NodeScript
	NodeValue
	NodeText
	NodePlot
	NodeDiagram
	NodeScene3D
	NodeCallout
)

// Node is one declarative element in a <Lab> AST.
type Node struct {
	Kind    NodeKind
	Row     *RowSpec
	Tabs    *TabsSpec
	Control *ControlSpec
	Preset  *PresetSpec
	Let     *LetSpec
	Script  *ScriptSpec
	Value   *ValueSpec
	Text    *TextSpec
	Plot    *PlotSpec
	Diagram *DiagramSpec
	Scene3D *Scene3DSpec
	Callout *CalloutSpec
}

// LabSpec is the parsed AST of a <Lab> block.
type LabSpec struct {
	ID            string
	Title         string
	ImplicitRoot  bool
	Streaming     bool
	HeldBackBytes int
	Children      []Node
	Controls      []ControlSpec
	Presets       []PresetSpec
	Lets          []LetSpec
	Scripts       []ScriptSpec
	Values        []ValueSpec
	Texts         []TextSpec
	Plots         []PlotSpec
	Diagrams      []DiagramSpec
	Scenes3D      []Scene3DSpec
	Callouts      []CalloutSpec
	Diagnostics   []Diagnostic
}

// RowSpec lays out child elements horizontally side-by-side.
type RowSpec struct {
	Gap      float64
	Children []Node
}

// TabsSpec is a tabbed container controlled by Name and initial Value.
type TabsSpec struct {
	Name  string
	Value string
	Tabs  []TabSpec
}

// TabSpec is a single selectable pane inside <Tabs>.
type TabSpec struct {
	ID       string
	Title    string
	Children []Node
}

// ControlKind identifies an interactive input control.
type ControlKind uint8

const (
	ControlSlider ControlKind = iota + 1
	ControlNumber
	ControlChoice
	ControlToggle
)

func (k ControlKind) String() string {
	switch k {
	case ControlSlider:
		return "slider"
	case ControlNumber:
		return "number"
	case ControlChoice:
		return "choice"
	case ControlToggle:
		return "toggle"
	default:
		return "unknown"
	}
}

// ControlSpec describes <Slider>, <Number>, <Choice>, or <Toggle>.
type ControlSpec struct {
	Kind    ControlKind
	Name    string
	Label   string
	Min     float64
	Max     float64
	HasMin  bool
	HasMax  bool
	Step    float64
	NumVal  float64
	StrVal  string
	BoolVal bool
	Options []string
	Unit    string
}

// ValueKind returns the ValueKind produced by this control.
func (c ControlSpec) ValueKind() ValueKind {
	switch c.Kind {
	case ControlSlider, ControlNumber:
		return KindNumber
	case ControlChoice:
		return KindString
	case ControlToggle:
		return KindBool
	default:
		return KindNumber
	}
}

// DefaultValue returns the normalized initial default Value of this control.
func (c ControlSpec) DefaultValue() Value {
	switch c.Kind {
	case ControlSlider, ControlNumber:
		return NumberValue(c.NumVal)
	case ControlChoice:
		return StringValue(c.StrVal)
	case ControlToggle:
		return BoolValue(c.BoolVal)
	default:
		return NumberValue(0)
	}
}

// ClampValue normalizes and clamps an arbitrary Value to this control's domain.
// The boolean return is false only if the incoming Value kind is incompatible
// and could not be coerced cleanly when strict type checking is desired.
func (c ControlSpec) ClampValue(v Value) Value {
	switch c.Kind {
	case ControlSlider:
		n := v.AsFloat()
		if math.IsNaN(n) || math.IsInf(n, 0) {
			n = c.NumVal
		}
		if n < c.Min {
			n = c.Min
		}
		if n > c.Max {
			n = c.Max
		}
		return NumberValue(n)
	case ControlNumber:
		n := v.AsFloat()
		if math.IsNaN(n) || math.IsInf(n, 0) {
			n = c.NumVal
		}
		if c.HasMin && n < c.Min {
			n = c.Min
		}
		if c.HasMax && n > c.Max {
			n = c.Max
		}
		return NumberValue(n)
	case ControlChoice:
		s := strings.TrimSpace(v.AsString())
		if len(c.Options) == 0 {
			return StringValue(s)
		}
		for _, opt := range c.Options {
			if opt == s {
				return StringValue(opt)
			}
		}
		for _, opt := range c.Options {
			if strings.EqualFold(opt, s) {
				return StringValue(opt)
			}
		}
		return StringValue(c.StrVal)
	case ControlToggle:
		return BoolValue(v.AsBool())
	default:
		return v
	}
}

// ParseRawValue parses a string literal (e.g. from <Preset set="k=v">) into a
// valid clamped Value for this control.
func (c ControlSpec) ParseRawValue(raw string) (Value, bool) {
	s := strings.TrimSpace(raw)
	s = trimMatchingQuotes(s)
	switch c.Kind {
	case ControlSlider, ControlNumber:
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return c.DefaultValue(), false
		}
		return c.ClampValue(NumberValue(f)), true
	case ControlToggle:
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true", "1", "yes", "on":
			return BoolValue(true), true
		case "false", "0", "no", "off":
			return BoolValue(false), true
		default:
			return c.DefaultValue(), false
		}
	case ControlChoice:
		if len(c.Options) == 0 {
			return StringValue(s), true
		}
		for _, opt := range c.Options {
			if strings.EqualFold(opt, s) {
				return StringValue(opt), true
			}
		}
		return c.DefaultValue(), false
	default:
		return StringValue(s), true
	}
}

// PresetAssignment represents one k=v assignment inside <Preset set="...">.
type PresetAssignment struct {
	Name     string
	RawValue string
}

// PresetSpec describes <Preset label="..." set="k=v, ..." reset />.
type PresetSpec struct {
	ID    string
	Label string
	Set   []PresetAssignment
	Reset bool
}

// LetSpec describes <Let name="..." value="expr" />.
type LetSpec struct {
	Name   string
	Expr   string
	Offset int
}

// ScriptSpec describes <Script>...JS...</Script>.
type ScriptSpec struct {
	Code    string
	Pending bool // true when </Script> has not yet arrived while streaming
	Offset  int
}

// ValueSpec describes <Value label="..." value="expr" unit="%" digits="2" tone="..." />.
type ValueSpec struct {
	Label     string
	Expr      string
	Unit      string
	Digits    int
	HasDigits bool
	Tone      string
	Offset    int
}

// TextSegment is either a literal text/TeX run or an inline {expr} interpolation.
type TextSegment struct {
	IsExpr bool
	Text   string // literal text when !IsExpr, or expression source when IsExpr
}

// TextSpec describes <Text>Supports inline {expr} and $TeX$ text</Text>.
type TextSpec struct {
	Raw      string
	Segments []TextSegment
	Pending  bool // true when trailing {expr is unclosed while streaming
	Offset   int
}

// CalloutSpec describes <Callout when="expr" anchor="heading-or-slug" tone="warning">text</Callout>.
type CalloutSpec struct {
	When   string // visibility expression; empty means always visible
	Anchor string // document heading or slug to jump to; may be empty
	Tone   string // "info" | "primary" | "success" | "warning" | "danger"
	Text   TextSpec
	Offset int
}

// PlotSpec describes <Plot ...> containing <Curve>, <Point>, and <Bars>.
type PlotSpec struct {
	Title    string
	XVar     string
	FromExpr string
	ToExpr   string
	Samples  int
	XLabel   string
	YLabel   string
	YMinExpr string
	YMaxExpr string
	Scale    string // "linear" | "log"
	Height   float64
	Curves   []CurveSpec
	Points   []PlotPointSpec
	Bars     []BarsSpec
	Offset   int
}

// CurveSpec describes <Curve y="..." label="..." dashed tone="..." />.
type CurveSpec struct {
	XExpr  string // optional parametric x(t) or script array name
	YExpr  string
	Label  string
	Dashed bool
	Tone   string
	Offset int
}

// PlotPointSpec describes <Point x="..." y="..." label="..." tone="..." />.
type PlotPointSpec struct {
	XExpr    string
	YExpr    string
	Label    string
	Segments []TextSegment
	Tone     string
	Offset   int
}

// BarsSpec describes <Bars labels="A,B,C" values="expr1,expr2,expr3" label="..." />.
type BarsSpec struct {
	Labels     []string
	ValueExprs []string
	Label      string
	Tone       string
	Offset     int
}

// DiagramPrimitiveKind discriminates 2D geometric primitives inside <Diagram>.
type DiagramPrimitiveKind uint8

const (
	DiagramRect DiagramPrimitiveKind = iota + 1
	DiagramLine
	DiagramArrow
	DiagramCircle
	DiagramArc
	DiagramPolygon
	DiagramLabel
)

// DiagramSpec describes <Diagram title="..." xrange="-1.2,1.2" yrange="-1.1,1.1" height="240">.
type DiagramSpec struct {
	Title      string
	XRange     [2]string
	YRange     [2]string
	Height     float64
	Primitives []DiagramPrimitiveSpec
	Offset     int
}

// DiagramPrimitiveSpec holds any 2D child primitive of <Diagram>.
type DiagramPrimitiveSpec struct {
	Kind      DiagramPrimitiveKind
	XExpr     string
	YExpr     string
	WExpr     string
	HExpr     string
	X1Expr    string
	Y1Expr    string
	X2Expr    string
	Y2Expr    string
	CXExpr    string
	CYExpr    string
	RExpr     string
	StartExpr string // degrees for <Arc>
	EndExpr   string // degrees for <Arc>
	WidthExpr string
	Points    [][2]string // coordinate expression pairs for <Polygon>
	Text      string
	Segments  []TextSegment
	Pending   bool // true if trailing {expr in text is unclosed while streaming
	Tone      string
	Dashed    bool
	Muted     bool
	Fill      bool
	HasFill   bool
	Offset    int
}

// Scene3DSpec describes <Scene3D title="..." azimuth="32" elevation="24" height="240">.
type Scene3DSpec struct {
	ID        string
	Title     string
	Azimuth   float64
	Elevation float64
	Height    float64
	Meshes    []Mesh3DSpec
	Curves    []Curve3DSpec
	Points    []Point3DSpec
	Arrows    []Arrow3DSpec
	Offset    int
}

// Mesh3DSpec describes <Mesh3D u="0,2*pi" v="0,pi/2" usteps="28" vsteps="20" x="..." y="..." z="..." wireframe="true|false" tone="..." />.
type Mesh3DSpec struct {
	UVar      string
	VVar      string
	URange    [2]string
	VRange    [2]string
	USteps    int
	VSteps    int
	XExpr     string
	YExpr     string
	ZExpr     string
	Wireframe bool
	Tone      string
	Label     string
	Offset    int
}

// Curve3DSpec describes <Curve3D t="0,2*pi" steps="96" x="..." y="..." z="..." dashed tone="..." />.
type Curve3DSpec struct {
	TVar   string
	TRange [2]string
	Steps  int
	XExpr  string
	YExpr  string
	ZExpr  string
	Dashed bool
	Tone   string
	Label  string
	Offset int
}

// Point3DSpec describes <Point3D x="..." y="..." z="..." label="P(n)" tone="..." />.
type Point3DSpec struct {
	XExpr    string
	YExpr    string
	ZExpr    string
	Label    string
	Segments []TextSegment
	Tone     string
	Offset   int
}

// Arrow3DSpec describes <Arrow3D x1="..." y1="..." z1="..." x2="..." y2="..." z2="..." label="..." tone="..." />.
type Arrow3DSpec struct {
	X1Expr   string
	Y1Expr   string
	Z1Expr   string
	X2Expr   string
	Y2Expr   string
	Z2Expr   string
	Label    string
	Segments []TextSegment
	Tone     string
	Dashed   bool
	Offset   int
}

func trimMatchingQuotes(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}
