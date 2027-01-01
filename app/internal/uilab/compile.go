package uilab

import (
	"fmt"
	"math"
	"strings"
)

// CompiledLab is an immutable compiled representation of a <Lab> block ready
// for fast repeated Evaluate(...) calls as sliders or 3D orbits move.
type CompiledLab struct {
	Raw           string
	Streaming     bool
	Spec          *LabSpec
	ID            string
	Title         string
	ImplicitRoot  bool
	HeldBackBytes int

	Controls      []ControlSpec
	ControlByName map[string]int
	TabsSpecs     []TabsSpec
	Presets       []PresetSpec
	Diagnostics   []Diagnostic

	syms       *SymbolTable
	hasScripts bool
	lets       []compiledLet
	scripts    []ScriptSpec
	children   []compiledNode
}

type compiledLet struct {
	spec    LetSpec
	slot    int
	expr    *CompiledExpr
	pending bool
}

type compiledSegment struct {
	isExpr        bool
	lit           string
	expr          *CompiledExpr
	singleVarSlot int
	pending       bool
}

type compiledText struct {
	spec     TextSpec
	segments []compiledSegment
	pending  bool
}

type compiledCallout struct {
	spec     CalloutSpec
	when     *CompiledExpr // nil when the callout is always visible
	pending  bool          // the when expression cannot be evaluated yet
	segments []compiledSegment
}

type compiledValue struct {
	spec    ValueSpec
	expr    *CompiledExpr
	pending bool
}

type compiledCurve struct {
	spec    CurveSpec
	xExpr   *CompiledExpr
	yExpr   *CompiledExpr
	xSlot   int
	pending bool
}

type compiledPlotPoint struct {
	spec     PlotPointSpec
	xExpr    *CompiledExpr
	yExpr    *CompiledExpr
	segments []compiledSegment
	pending  bool
}

type compiledBars struct {
	spec    BarsSpec
	exprs   []*CompiledExpr
	pending bool
}

type compiledPlot struct {
	spec     PlotSpec
	xSlot    int
	fromExpr *CompiledExpr
	toExpr   *CompiledExpr
	yminExpr *CompiledExpr
	ymaxExpr *CompiledExpr
	curves   []compiledCurve
	points   []compiledPlotPoint
	bars     []compiledBars
	pending  bool
}

type compiledDiagramPrim struct {
	spec      DiagramPrimitiveSpec
	xExpr     *CompiledExpr
	yExpr     *CompiledExpr
	wExpr     *CompiledExpr
	hExpr     *CompiledExpr
	x1Expr    *CompiledExpr
	y1Expr    *CompiledExpr
	x2Expr    *CompiledExpr
	y2Expr    *CompiledExpr
	cxExpr    *CompiledExpr
	cyExpr    *CompiledExpr
	rExpr     *CompiledExpr
	startExpr *CompiledExpr
	endExpr   *CompiledExpr
	widthExpr *CompiledExpr
	points    [][2]*CompiledExpr
	segments  []compiledSegment
	pending   bool
}

type compiledDiagram struct {
	spec    DiagramSpec
	xLo     *CompiledExpr
	xHi     *CompiledExpr
	yLo     *CompiledExpr
	yHi     *CompiledExpr
	prims   []compiledDiagramPrim
	pending bool
}

type compiledMesh3D struct {
	spec    Mesh3DSpec
	uSlot   int
	vSlot   int
	uLo     *CompiledExpr
	uHi     *CompiledExpr
	vLo     *CompiledExpr
	vHi     *CompiledExpr
	xExpr   *CompiledExpr
	yExpr   *CompiledExpr
	zExpr   *CompiledExpr
	pending bool
}

type compiledCurve3D struct {
	spec    Curve3DSpec
	tSlot   int
	tLo     *CompiledExpr
	tHi     *CompiledExpr
	xExpr   *CompiledExpr
	yExpr   *CompiledExpr
	zExpr   *CompiledExpr
	pending bool
}

type compiledPoint3D struct {
	spec     Point3DSpec
	xExpr    *CompiledExpr
	yExpr    *CompiledExpr
	zExpr    *CompiledExpr
	segments []compiledSegment
	pending  bool
}

type compiledArrow3D struct {
	spec     Arrow3DSpec
	x1Expr   *CompiledExpr
	y1Expr   *CompiledExpr
	z1Expr   *CompiledExpr
	x2Expr   *CompiledExpr
	y2Expr   *CompiledExpr
	z2Expr   *CompiledExpr
	segments []compiledSegment
	pending  bool
}

type compiledScene3D struct {
	spec    Scene3DSpec
	meshes  []compiledMesh3D
	curves  []compiledCurve3D
	points  []compiledPoint3D
	arrows  []compiledArrow3D
	pending bool
}

type compiledRow struct {
	gap      float64
	children []compiledNode
}

type compiledTab struct {
	id       string
	title    string
	children []compiledNode
}

type compiledTabs struct {
	spec TabsSpec
	slot int
	tabs []compiledTab
}

type compiledNode struct {
	kind    NodeKind
	row     *compiledRow
	tabs    *compiledTabs
	control *ControlSpec
	preset  *PresetSpec
	value   *compiledValue
	text    *compiledText
	plot    *compiledPlot
	diagram *compiledDiagram
	scene3d *compiledScene3D
	callout *compiledCallout
}

// EvaluatedLab is a pre-evaluated UI snapshot containing pure scalar readouts,
// interpolated text strings, and resolved 2D/3D numeric geometry ready for .Draw(...)
// without running any parser or JS VM on the paint thread.
type EvaluatedLab struct {
	ID           string
	Title        string
	Streaming    bool
	Pending      bool
	Values       map[string]Value
	Controls     []EvalControl
	Presets      []PresetSpec
	Readouts     []EvalValue
	Texts        []EvalText
	Plots        []EvalPlot
	Diagrams     []EvalDiagram
	Scenes3D     []EvalScene3D
	Callouts     []EvalCallout // visible callouts only, in document order
	Children     []EvalNode
	TotalSamples int
	Diagnostics  []Diagnostic
}

// EvalNode is one pre-evaluated visual element in the layout tree.
type EvalNode struct {
	Kind    NodeKind
	Row     *EvalRow
	Tabs    *EvalTabs
	Control *EvalControl
	Preset  *PresetSpec
	Value   *EvalValue
	Text    *EvalText
	Plot    *EvalPlot
	Diagram *EvalDiagram
	Scene3D *EvalScene3D
	Callout *EvalCallout
}

// EvalRow is a horizontal side-by-side layout group.
type EvalRow struct {
	Gap      float64
	Children []EvalNode
}

// EvalTabs is an evaluated tabbed container with active pane resolved.
type EvalTabs struct {
	Name     string
	ActiveID string
	Tabs     []EvalTab
}

// EvalTab is a single tab pane inside EvalTabs.
type EvalTab struct {
	ID       string
	Title    string
	Active   bool
	Children []EvalNode
}

// EvalControl pairs a ControlSpec with its clamped active Value and display text.
type EvalControl struct {
	Kind      ControlKind
	Spec      ControlSpec
	Value     Value
	Formatted string
}

// EvalValue is an evaluated <Value> numeric readout.
type EvalValue struct {
	Label      string
	Raw        float64
	Valid      bool
	Pending    bool
	Unit       string
	Digits     int
	Tone       string
	NumberText string
	Formatted  string
	Offset     int
}

// EvalText is an evaluated <Text> block with {expr} segments resolved and $TeX$ preserved.
type EvalText struct {
	Text    string
	Pending bool
	Offset  int
}

// EvalCallout is a <Callout> whose when condition currently holds. RenderCallout draws it.
type EvalCallout struct {
	Text    string
	Anchor  string
	Tone    string // "info" | "primary" | "success" | "warning" | "danger"
	Pending bool
	Offset  int // source offset; identifies the callout within its Lab
}

// PlotSample is a single 2D sample along an evaluated <Curve>.
// Valid is false for NaN, Inf, or non-positive log-scale values (rendered as break gaps).
type PlotSample struct {
	X     float64
	Y     float64
	Valid bool
}

// EvalCurve is an evaluated <Curve> polyline inside <Plot>.
type EvalCurve struct {
	Label   string
	Tone    string
	Dashed  bool
	Pending bool
	Points  []PlotSample
}

// EvalPlotPoint is an evaluated <Point> marker inside <Plot>.
type EvalPlotPoint struct {
	X       float64
	Y       float64
	Valid   bool
	Pending bool
	Label   string
	Tone    string
}

// EvalBarItem is one bar inside <Bars>.
type EvalBarItem struct {
	Label string
	Value float64
	Valid bool
}

// EvalBars is an evaluated <Bars> series inside <Plot>.
type EvalBars struct {
	Label   string
	Tone    string
	Pending bool
	Items   []EvalBarItem
}

// EvalPlot is a pre-evaluated 2D function/series plot with guaranteed finite non-zero axis spans.
type EvalPlot struct {
	Title    string
	XLabel   string
	YLabel   string
	Scale    string
	Height   float64
	XMin     float64
	XMax     float64
	YMin     float64
	YMax     float64
	AutoYMin bool
	AutoYMax bool
	Pending  bool
	Curves   []EvalCurve
	Points   []EvalPlotPoint
	Bars     []EvalBars
	Offset   int
}

// EvalDiagramPrimitive is a pre-evaluated 2D geometric shape or label inside <Diagram>.
type EvalDiagramPrimitive struct {
	Kind     DiagramPrimitiveKind
	Valid    bool
	Pending  bool
	Tone     string
	Dashed   bool
	Muted    bool
	Fill     bool
	HasFill  bool
	Width    float64
	X        float64
	Y        float64
	W        float64
	H        float64
	X1       float64
	Y1       float64
	X2       float64
	Y2       float64
	CX       float64
	CY       float64
	R        float64
	StartDeg float64
	EndDeg   float64
	Points   [][2]float64
	Text     string
}

// EvalDiagram is a pre-evaluated 2D coordinate canvas with guaranteed finite non-zero ranges.
type EvalDiagram struct {
	Title      string
	XRange     [2]float64
	YRange     [2]float64
	Height     float64
	Pending    bool
	Primitives []EvalDiagramPrimitive
	Offset     int
}

// Point3DSample is a resolved 3D vertex/point with NaN/Inf validity flag.
type Point3DSample struct {
	X     float64
	Y     float64
	Z     float64
	Valid bool
}

// EvalMesh3D is a pre-evaluated parametric 3D surface grid of Rows x Cols vertices
// where Rows = USteps + 1 and Cols = VSteps + 1, indexed as Vertices[i*Cols + j].
type EvalMesh3D struct {
	Label     string
	Tone      string
	Wireframe bool
	Pending   bool
	USteps    int
	VSteps    int
	Rows      int
	Cols      int
	Vertices  []Point3DSample
}

// EvalCurve3D is a pre-evaluated 3D parametric polyline.
type EvalCurve3D struct {
	Label   string
	Tone    string
	Dashed  bool
	Pending bool
	Points  []Point3DSample
}

// EvalPoint3D is a pre-evaluated 3D point marker.
type EvalPoint3D struct {
	X       float64
	Y       float64
	Z       float64
	Valid   bool
	Pending bool
	Label   string
	Tone    string
}

// EvalArrow3D is a pre-evaluated 3D vector arrow.
type EvalArrow3D struct {
	X1      float64
	Y1      float64
	Z1      float64
	X2      float64
	Y2      float64
	Z2      float64
	Valid   bool
	Pending bool
	Label   string
	Tone    string
	Dashed  bool
}

// EvalScene3D is a pre-evaluated 3D viewport snapshot.
type EvalScene3D struct {
	ID        string
	Title     string
	Azimuth   float64
	Elevation float64
	Height    float64
	Pending   bool
	Meshes    []EvalMesh3D
	Curves    []EvalCurve3D
	Points    []EvalPoint3D
	Arrows    []EvalArrow3D
	Offset    int
}

// Compile parses raw <Lab> source and pre-compiles all expressions into fast Go closures.
func Compile(raw string, streaming bool) *CompiledLab {
	spec := Parse(raw, streaming)
	syms := NewSymbolTable()

	ctrlByName := make(map[string]int, len(spec.Controls))
	for i, c := range spec.Controls {
		syms.Declare(c.Name)
		if _, exists := ctrlByName[c.Name]; !exists {
			ctrlByName[c.Name] = i
		}
	}
	for _, ls := range spec.Lets {
		if ls.Name != "" {
			syms.Declare(ls.Name)
		}
	}
	var tabsSpecs []TabsSpec
	collectTabsSpecs(spec.Children, syms, &tabsSpecs)

	cl := &CompiledLab{
		Raw:           raw,
		Streaming:     streaming,
		Spec:          spec,
		ID:            spec.ID,
		Title:         spec.Title,
		ImplicitRoot:  spec.ImplicitRoot,
		HeldBackBytes: spec.HeldBackBytes,
		Controls:      spec.Controls,
		ControlByName: ctrlByName,
		TabsSpecs:     tabsSpecs,
		Presets:       spec.Presets,
		Diagnostics:   append([]Diagnostic(nil), spec.Diagnostics...),
		syms:          syms,
		hasScripts:    len(spec.Scripts) > 0,
		scripts:       spec.Scripts,
	}

	c := &labCompiler{lab: cl}
	for _, ls := range spec.Lets {
		slot := syms.Declare(ls.Name)
		ce, pending := c.compileExpr(ls.Expr, nil, "let", "value", ls.Offset)
		cl.lets = append(cl.lets, compiledLet{
			spec:    ls,
			slot:    slot,
			expr:    ce,
			pending: pending,
		})
	}
	cl.children = c.compileNodes(spec.Children)
	return cl
}

func collectTabsSpecs(nodes []Node, syms *SymbolTable, out *[]TabsSpec) {
	for _, n := range nodes {
		switch n.Kind {
		case NodeRow:
			if n.Row != nil {
				collectTabsSpecs(n.Row.Children, syms, out)
			}
		case NodeTabs:
			if n.Tabs != nil {
				syms.Declare(n.Tabs.Name)
				*out = append(*out, *n.Tabs)
				for _, tb := range n.Tabs.Tabs {
					collectTabsSpecs(tb.Children, syms, out)
				}
			}
		}
	}
}

type labCompiler struct {
	lab *CompiledLab
}

func (c *labCompiler) addDiag(sev Severity, tag, attr, msg string, offset int) {
	c.lab.Diagnostics = append(c.lab.Diagnostics, Diagnostic{
		Severity: sev,
		Tag:      tag,
		Attr:     attr,
		Message:  msg,
		Offset:   offset,
	})
}

func (c *labCompiler) compileExpr(raw string, locals []string, tag, attr string, offset int) (*CompiledExpr, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if c.lab.Streaming {
			return nil, true
		}
		c.addDiag(SeverityError, tag, attr, fmt.Sprintf("<%s> empty expression in %s", tag, attr), offset)
		return nil, true
	}
	ce, err := CompileExprWithSymbols(trimmed, c.lab.syms, locals)
	if err != nil {
		if c.lab.Streaming {
			return nil, true
		}
		c.addDiag(SeverityError, tag, attr, err.Error(), offset)
		return nil, true
	}
	// Static forward-reference check when no <Script> can introduce dynamic bindings.
	if !c.lab.hasScripts {
		for _, slot := range ce.FreeSlots {
			if !c.lab.syms.IsDeclared(slot) {
				if c.lab.Streaming {
					return ce, true
				}
				c.addDiag(SeverityError, tag, attr, fmt.Sprintf("undeclared identifier %q", c.lab.syms.Name(slot)), offset)
				return ce, true
			}
		}
	}
	return ce, false
}

func (c *labCompiler) compileOptExpr(raw string, defVal float64, locals []string, tag, attr string, offset int) (*CompiledExpr, bool) {
	if strings.TrimSpace(raw) == "" {
		return &CompiledExpr{
			Raw:      "",
			Fn:       func(*EvalEnv) float64 { return defVal },
			IsConst:  true,
			ConstVal: defVal,
		}, false
	}
	return c.compileExpr(raw, locals, tag, attr, offset)
}

func (c *labCompiler) compileSegments(segs []TextSegment, tag string, offset int) ([]compiledSegment, bool) {
	if len(segs) == 0 {
		return nil, false
	}
	out := make([]compiledSegment, 0, len(segs))
	anyPending := false
	for _, seg := range segs {
		if !seg.IsExpr {
			out = append(out, compiledSegment{isExpr: false, lit: seg.Text})
			continue
		}
		singleSlot := -1
		if isSimpleIdent(seg.Text) {
			if slot, ok := c.lab.syms.Lookup(seg.Text); ok {
				singleSlot = slot
			}
		}
		ce, pending := c.compileExpr(seg.Text, nil, tag, "expr", offset)
		if pending {
			anyPending = true
		}
		out = append(out, compiledSegment{
			isExpr:        true,
			expr:          ce,
			singleVarSlot: singleSlot,
			pending:       pending,
		})
	}
	return out, anyPending
}

func isSimpleIdent(s string) bool {
	if s == "" || !isIdentStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isIdentCont(s[i]) {
			return false
		}
	}
	return true
}

func (c *labCompiler) compileNodes(nodes []Node) []compiledNode {
	var out []compiledNode
	for _, n := range nodes {
		switch n.Kind {
		case NodeLet, NodeScript:
			// Handled at Lab scope prior to visual tree evaluation.
			continue
		case NodeRow:
			if n.Row == nil {
				continue
			}
			out = append(out, compiledNode{
				kind: NodeRow,
				row: &compiledRow{
					gap:      n.Row.Gap,
					children: c.compileNodes(n.Row.Children),
				},
			})
		case NodeTabs:
			if n.Tabs == nil {
				continue
			}
			ct := &compiledTabs{
				spec: *n.Tabs,
				slot: c.lab.syms.Declare(n.Tabs.Name),
			}
			for _, tb := range n.Tabs.Tabs {
				ct.tabs = append(ct.tabs, compiledTab{
					id:       tb.ID,
					title:    tb.Title,
					children: c.compileNodes(tb.Children),
				})
			}
			out = append(out, compiledNode{kind: NodeTabs, tabs: ct})
		case NodeControl:
			if n.Control == nil {
				continue
			}
			ctrlCopy := *n.Control
			out = append(out, compiledNode{kind: NodeControl, control: &ctrlCopy})
		case NodePreset:
			if n.Preset == nil {
				continue
			}
			prCopy := *n.Preset
			out = append(out, compiledNode{kind: NodePreset, preset: &prCopy})
		case NodeValue:
			if n.Value == nil {
				continue
			}
			ce, pending := c.compileExpr(n.Value.Expr, nil, "value", "value", n.Value.Offset)
			out = append(out, compiledNode{
				kind: NodeValue,
				value: &compiledValue{
					spec:    *n.Value,
					expr:    ce,
					pending: pending,
				},
			})
		case NodeText:
			if n.Text == nil {
				continue
			}
			csegs, segPending := c.compileSegments(n.Text.Segments, "text", n.Text.Offset)
			out = append(out, compiledNode{
				kind: NodeText,
				text: &compiledText{
					spec:     *n.Text,
					segments: csegs,
					pending:  n.Text.Pending || segPending,
				},
			})
		case NodePlot:
			if n.Plot == nil {
				continue
			}
			cp := c.compilePlot(*n.Plot)
			out = append(out, compiledNode{kind: NodePlot, plot: cp})
		case NodeDiagram:
			if n.Diagram == nil {
				continue
			}
			cd := c.compileDiagram(*n.Diagram)
			out = append(out, compiledNode{kind: NodeDiagram, diagram: cd})
		case NodeScene3D:
			if n.Scene3D == nil {
				continue
			}
			cs := c.compileScene3D(*n.Scene3D)
			out = append(out, compiledNode{kind: NodeScene3D, scene3d: cs})
		case NodeCallout:
			if n.Callout == nil {
				continue
			}
			cc := &compiledCallout{spec: *n.Callout}
			if n.Callout.When != "" {
				cc.when, cc.pending = c.compileExpr(n.Callout.When, nil, "callout", "when", n.Callout.Offset)
			}
			cc.segments, _ = c.compileSegments(n.Callout.Text.Segments, "callout", n.Callout.Offset)
			out = append(out, compiledNode{kind: NodeCallout, callout: cc})
		}
	}
	return out
}

func (c *labCompiler) compilePlot(ps PlotSpec) *compiledPlot {
	xSlot := c.lab.syms.Intern(ps.XVar)
	locals := []string{ps.XVar}
	fromExpr, p1 := c.compileOptExpr(ps.FromExpr, 0, nil, "plot", "from", ps.Offset)
	toExpr, p2 := c.compileOptExpr(ps.ToExpr, 10, nil, "plot", "to", ps.Offset)
	var yminExpr, ymaxExpr *CompiledExpr
	var p3, p4 bool
	if ps.YMinExpr != "" {
		yminExpr, p3 = c.compileExpr(ps.YMinExpr, nil, "plot", "ymin", ps.Offset)
	}
	if ps.YMaxExpr != "" {
		ymaxExpr, p4 = c.compileExpr(ps.YMaxExpr, nil, "plot", "ymax", ps.Offset)
	}
	cp := &compiledPlot{
		spec:     ps,
		xSlot:    xSlot,
		fromExpr: fromExpr,
		toExpr:   toExpr,
		yminExpr: yminExpr,
		ymaxExpr: ymaxExpr,
		pending:  p1 || p2 || p3 || p4,
	}
	for _, cs := range ps.Curves {
		var xExpr *CompiledExpr
		var px bool
		if cs.XExpr != "" {
			xExpr, px = c.compileExpr(cs.XExpr, locals, "curve", "x", cs.Offset)
		}
		yExpr, py := c.compileExpr(cs.YExpr, locals, "curve", "y", cs.Offset)
		cp.curves = append(cp.curves, compiledCurve{
			spec:    cs,
			xExpr:   xExpr,
			yExpr:   yExpr,
			xSlot:   xSlot,
			pending: px || py,
		})
	}
	for _, pt := range ps.Points {
		xE, px := c.compileExpr(pt.XExpr, nil, "point", "x", pt.Offset)
		yE, py := c.compileExpr(pt.YExpr, nil, "point", "y", pt.Offset)
		segs, psg := c.compileSegments(pt.Segments, "point", pt.Offset)
		cp.points = append(cp.points, compiledPlotPoint{
			spec:     pt,
			xExpr:    xE,
			yExpr:    yE,
			segments: segs,
			pending:  px || py || psg,
		})
	}
	for _, bs := range ps.Bars {
		var exprs []*CompiledExpr
		bPending := false
		for _, ve := range bs.ValueExprs {
			ce, pb := c.compileExpr(ve, nil, "bars", "values", bs.Offset)
			if pb {
				bPending = true
			}
			exprs = append(exprs, ce)
		}
		cp.bars = append(cp.bars, compiledBars{
			spec:    bs,
			exprs:   exprs,
			pending: bPending,
		})
	}
	return cp
}

func (c *labCompiler) compileDiagram(ds DiagramSpec) *compiledDiagram {
	xLo, p1 := c.compileOptExpr(ds.XRange[0], -1, nil, "diagram", "xrange", ds.Offset)
	xHi, p2 := c.compileOptExpr(ds.XRange[1], 1, nil, "diagram", "xrange", ds.Offset)
	yLo, p3 := c.compileOptExpr(ds.YRange[0], -1, nil, "diagram", "yrange", ds.Offset)
	yHi, p4 := c.compileOptExpr(ds.YRange[1], 1, nil, "diagram", "yrange", ds.Offset)
	cd := &compiledDiagram{
		spec:    ds,
		xLo:     xLo,
		xHi:     xHi,
		yLo:     yLo,
		yHi:     yHi,
		pending: p1 || p2 || p3 || p4,
	}
	for _, pr := range ds.Primitives {
		cp := compiledDiagramPrim{spec: pr, pending: pr.Pending}
		var segP bool
		cp.segments, segP = c.compileSegments(pr.Segments, "diagram", pr.Offset)
		if segP {
			cp.pending = true
		}
		if pr.WidthExpr != "" {
			var wp bool
			cp.widthExpr, wp = c.compileOptExpr(pr.WidthExpr, 1.5, nil, "diagram", "width", pr.Offset)
			cp.pending = cp.pending || wp
		}
		switch pr.Kind {
		case DiagramRect:
			var px, py, pw, ph bool
			cp.xExpr, px = c.compileOptExpr(pr.XExpr, 0, nil, "rect", "x", pr.Offset)
			cp.yExpr, py = c.compileOptExpr(pr.YExpr, 0, nil, "rect", "y", pr.Offset)
			cp.wExpr, pw = c.compileOptExpr(pr.WExpr, 0, nil, "rect", "w", pr.Offset)
			cp.hExpr, ph = c.compileOptExpr(pr.HExpr, 0, nil, "rect", "h", pr.Offset)
			cp.pending = cp.pending || px || py || pw || ph
		case DiagramLine, DiagramArrow:
			tag := "line"
			if pr.Kind == DiagramArrow {
				tag = "arrow"
			}
			var p1, p2, p3, p4 bool
			cp.x1Expr, p1 = c.compileOptExpr(pr.X1Expr, 0, nil, tag, "x1", pr.Offset)
			cp.y1Expr, p2 = c.compileOptExpr(pr.Y1Expr, 0, nil, tag, "y1", pr.Offset)
			cp.x2Expr, p3 = c.compileOptExpr(pr.X2Expr, 0, nil, tag, "x2", pr.Offset)
			cp.y2Expr, p4 = c.compileOptExpr(pr.Y2Expr, 0, nil, tag, "y2", pr.Offset)
			cp.pending = cp.pending || p1 || p2 || p3 || p4
		case DiagramCircle:
			var p1, p2, p3 bool
			cp.cxExpr, p1 = c.compileOptExpr(pr.CXExpr, 0, nil, "circle", "cx", pr.Offset)
			cp.cyExpr, p2 = c.compileOptExpr(pr.CYExpr, 0, nil, "circle", "cy", pr.Offset)
			cp.rExpr, p3 = c.compileOptExpr(pr.RExpr, 0.5, nil, "circle", "r", pr.Offset)
			cp.pending = cp.pending || p1 || p2 || p3
		case DiagramArc:
			var p1, p2, p3, p4, p5 bool
			cp.cxExpr, p1 = c.compileOptExpr(pr.CXExpr, 0, nil, "arc", "cx", pr.Offset)
			cp.cyExpr, p2 = c.compileOptExpr(pr.CYExpr, 0, nil, "arc", "cy", pr.Offset)
			cp.rExpr, p3 = c.compileOptExpr(pr.RExpr, 0.5, nil, "arc", "r", pr.Offset)
			cp.startExpr, p4 = c.compileOptExpr(pr.StartExpr, 0, nil, "arc", "start", pr.Offset)
			cp.endExpr, p5 = c.compileOptExpr(pr.EndExpr, 90, nil, "arc", "end", pr.Offset)
			cp.pending = cp.pending || p1 || p2 || p3 || p4 || p5
		case DiagramPolygon:
			for _, pt := range pr.Points {
				pxE, px := c.compileExpr(pt[0], nil, "polygon", "points", pr.Offset)
				pyE, py := c.compileExpr(pt[1], nil, "polygon", "points", pr.Offset)
				cp.points = append(cp.points, [2]*CompiledExpr{pxE, pyE})
				cp.pending = cp.pending || px || py
			}
		case DiagramLabel:
			var px, py bool
			cp.xExpr, px = c.compileOptExpr(pr.XExpr, 0, nil, "label", "x", pr.Offset)
			cp.yExpr, py = c.compileOptExpr(pr.YExpr, 0, nil, "label", "y", pr.Offset)
			cp.pending = cp.pending || px || py
		}
		cd.prims = append(cd.prims, cp)
	}
	return cd
}

func (c *labCompiler) compileScene3D(ss Scene3DSpec) *compiledScene3D {
	cs := &compiledScene3D{spec: ss}
	for _, m := range ss.Meshes {
		uSlot := c.lab.syms.Intern(m.UVar)
		vSlot := c.lab.syms.Intern(m.VVar)
		locals := []string{m.UVar, m.VVar}
		uLo, p1 := c.compileOptExpr(m.URange[0], 0, nil, "mesh3d", "u", m.Offset)
		uHi, p2 := c.compileOptExpr(m.URange[1], 2*math.Pi, nil, "mesh3d", "u", m.Offset)
		vLo, p3 := c.compileOptExpr(m.VRange[0], 0, nil, "mesh3d", "v", m.Offset)
		vHi, p4 := c.compileOptExpr(m.VRange[1], math.Pi, nil, "mesh3d", "v", m.Offset)
		xE, px := c.compileOptExpr(m.XExpr, 0, locals, "mesh3d", "x", m.Offset)
		yE, py := c.compileOptExpr(m.YExpr, 0, locals, "mesh3d", "y", m.Offset)
		zE, pz := c.compileOptExpr(m.ZExpr, 0, locals, "mesh3d", "z", m.Offset)
		cs.meshes = append(cs.meshes, compiledMesh3D{
			spec:    m,
			uSlot:   uSlot,
			vSlot:   vSlot,
			uLo:     uLo,
			uHi:     uHi,
			vLo:     vLo,
			vHi:     vHi,
			xExpr:   xE,
			yExpr:   yE,
			zExpr:   zE,
			pending: p1 || p2 || p3 || p4 || px || py || pz,
		})
	}
	for _, cv := range ss.Curves {
		tSlot := c.lab.syms.Intern(cv.TVar)
		locals := []string{cv.TVar}
		tLo, p1 := c.compileOptExpr(cv.TRange[0], 0, nil, "curve3d", "t", cv.Offset)
		tHi, p2 := c.compileOptExpr(cv.TRange[1], 2*math.Pi, nil, "curve3d", "t", cv.Offset)
		xE, px := c.compileOptExpr(cv.XExpr, 0, locals, "curve3d", "x", cv.Offset)
		yE, py := c.compileOptExpr(cv.YExpr, 0, locals, "curve3d", "y", cv.Offset)
		zE, pz := c.compileOptExpr(cv.ZExpr, 0, locals, "curve3d", "z", cv.Offset)
		cs.curves = append(cs.curves, compiledCurve3D{
			spec:    cv,
			tSlot:   tSlot,
			tLo:     tLo,
			tHi:     tHi,
			xExpr:   xE,
			yExpr:   yE,
			zExpr:   zE,
			pending: p1 || p2 || px || py || pz,
		})
	}
	for _, pt := range ss.Points {
		xE, px := c.compileOptExpr(pt.XExpr, 0, nil, "point3d", "x", pt.Offset)
		yE, py := c.compileOptExpr(pt.YExpr, 0, nil, "point3d", "y", pt.Offset)
		zE, pz := c.compileOptExpr(pt.ZExpr, 0, nil, "point3d", "z", pt.Offset)
		segs, psg := c.compileSegments(pt.Segments, "point3d", pt.Offset)
		cs.points = append(cs.points, compiledPoint3D{
			spec:     pt,
			xExpr:    xE,
			yExpr:    yE,
			zExpr:    zE,
			segments: segs,
			pending:  px || py || pz || psg,
		})
	}
	for _, ar := range ss.Arrows {
		x1, p1 := c.compileOptExpr(ar.X1Expr, 0, nil, "arrow3d", "x1", ar.Offset)
		y1, p2 := c.compileOptExpr(ar.Y1Expr, 0, nil, "arrow3d", "y1", ar.Offset)
		z1, p3 := c.compileOptExpr(ar.Z1Expr, 0, nil, "arrow3d", "z1", ar.Offset)
		x2, p4 := c.compileOptExpr(ar.X2Expr, 0, nil, "arrow3d", "x2", ar.Offset)
		y2, p5 := c.compileOptExpr(ar.Y2Expr, 0, nil, "arrow3d", "y2", ar.Offset)
		z2, p6 := c.compileOptExpr(ar.Z2Expr, 0, nil, "arrow3d", "z2", ar.Offset)
		segs, psg := c.compileSegments(ar.Segments, "arrow3d", ar.Offset)
		cs.arrows = append(cs.arrows, compiledArrow3D{
			spec:     ar,
			x1Expr:   x1,
			y1Expr:   y1,
			z1Expr:   z1,
			x2Expr:   x2,
			y2Expr:   y2,
			z2Expr:   z2,
			segments: segs,
			pending:  p1 || p2 || p3 || p4 || p5 || p6 || psg,
		})
	}
	return cs
}

// Evaluate computes a complete UI snapshot from a CompiledLab and control overrides.
func Evaluate(lab *CompiledLab, vals map[string]Value) *EvaluatedLab {
	if lab == nil {
		return &EvaluatedLab{Values: map[string]Value{}}
	}

	env := NewEvalEnv(lab.syms)
	resolvedVals := make(map[string]Value, len(lab.Controls)+len(lab.TabsSpecs))
	evalControls := make([]EvalControl, 0, len(lab.Controls))
	var scriptInputs []ScriptInput

	// 1. Resolve all interactive controls (clamping overrides to [min, max] / options).
	for _, ctrl := range lab.Controls {
		v := ctrl.DefaultValue()
		if vals != nil {
			if override, ok := vals[ctrl.Name]; ok {
				v = ctrl.ClampValue(override)
			}
		}
		resolvedVals[ctrl.Name] = v
		env.SetValue(ctrl.Name, v)
		scriptInputs = append(scriptInputs, ScriptInput{Name: ctrl.Name, Val: v})
		evalControls = append(evalControls, EvalControl{
			Kind:      ctrl.Kind,
			Spec:      ctrl,
			Value:     v,
			Formatted: formatControlDisplay(v, ctrl.Unit),
		})
	}

	// Resolve <Tabs name="..." value="..."> state as string bindings too.
	for _, ts := range lab.TabsSpecs {
		active := ts.Value
		if vals != nil {
			if override, ok := vals[ts.Name]; ok {
				cand := override.AsString()
				for _, tb := range ts.Tabs {
					if tb.ID == cand {
						active = cand
						break
					}
				}
			}
		}
		if active == "" && len(ts.Tabs) > 0 {
			active = ts.Tabs[0].ID
		}
		tv := StringValue(active)
		resolvedVals[ts.Name] = tv
		env.SetValue(ts.Name, tv)
		scriptInputs = append(scriptInputs, ScriptInput{Name: ts.Name, Val: tv})
	}

	diags := append([]Diagnostic(nil), lab.Diagnostics...)
	diagSeen := make(map[string]bool, len(diags))
	for _, d := range diags {
		diagSeen[d.Tag+":"+d.Message] = true
	}
	addRuntimeDiag := func(sev Severity, tag, attr, msg string, offset int) {
		k := tag + ":" + msg
		if diagSeen[k] {
			return
		}
		diagSeen[k] = true
		diags = append(diags, Diagnostic{
			Severity: sev,
			Tag:      tag,
			Attr:     attr,
			Message:  msg,
			Offset:   offset,
		})
	}

	// 2. Evaluate <Let> declarations whose dependencies are already satisfied (pre-<Script> pass).
	letDone := make([]bool, len(lab.lets))
	resolveReadyLets := func() {
		for pass := 0; pass < len(lab.lets); pass++ {
			progressed := false
			for i, cl := range lab.lets {
				if letDone[i] || cl.expr == nil {
					continue
				}
				if len(cl.expr.MissingVars(env)) == 0 {
					v := cl.expr.Eval(env)
					env.SetSlot(cl.slot, v)
					scriptInputs = append(scriptInputs, ScriptInput{Name: cl.spec.Name, Val: NumberValue(v)})
					letDone[i] = true
					progressed = true
				}
			}
			if !progressed {
				break
			}
		}
	}
	resolveReadyLets()

	// 3. Execute completed <Script> blocks (holding unclosed scripts Pending per Rule 3).
	anyScriptPending := false
	for _, sc := range lab.scripts {
		if sc.Pending {
			anyScriptPending = true
			continue
		}
		if strings.TrimSpace(sc.Code) == "" {
			continue
		}
		out, err := EvalScript(sc.Code, scriptInputs)
		if err != nil {
			addRuntimeDiag(SeverityError, "script", "", err.Error(), sc.Offset)
			continue
		}
		for k, num := range out.Scalars {
			env.SetNumber(k, num)
			scriptInputs = append(scriptInputs, ScriptInput{Name: k, Val: NumberValue(num)})
		}
		for k, arr := range out.Arrays {
			env.SetArray(k, arr)
		}
	}

	// 4. Evaluate remaining <Let> declarations that depend on <Script> outputs.
	resolveReadyLets()
	for i, cl := range lab.lets {
		if !letDone[i] {
			if !lab.Streaming && !anyScriptPending && cl.expr != nil {
				missing := cl.expr.MissingVars(env)
				if len(missing) > 0 {
					addRuntimeDiag(SeverityError, "let", "value", fmt.Sprintf("undeclared identifier %q in <Let name=%q>", missing[0], cl.spec.Name), cl.spec.Offset)
				}
			}
		}
	}

	// 5. Compute proportional sample budget scale factor so total points <= MaxTotalSamples (200,000).
	requestedSamples := countRequestedSamples(lab.children)
	sampleScale := 1.0
	if requestedSamples > MaxTotalSamples {
		sampleScale = float64(MaxTotalSamples) / float64(requestedSamples)
	}

	ev := &labEvaluator{
		lab:              lab,
		env:              env,
		vals:             resolvedVals,
		anyScriptPending: anyScriptPending,
		sampleScale:      sampleScale,
		remainingBudget:  MaxTotalSamples,
		addDiag:          addRuntimeDiag,
	}

	out := &EvaluatedLab{
		ID:        lab.ID,
		Title:     lab.Title,
		Streaming: lab.Streaming,
		Pending:   anyScriptPending,
		Values:    resolvedVals,
		Controls:  evalControls,
		Presets:   lab.Presets,
	}
	out.Children = ev.evalNodes(lab.children, out)
	out.TotalSamples = MaxTotalSamples - ev.remainingBudget
	out.Diagnostics = diags
	return out
}

func countRequestedSamples(nodes []compiledNode) int {
	total := 0
	for _, n := range nodes {
		switch n.kind {
		case NodeRow:
			total += countRequestedSamples(n.row.children)
		case NodeTabs:
			for _, tb := range n.tabs.tabs {
				total += countRequestedSamples(tb.children)
			}
		case NodePlot:
			total += len(n.plot.curves) * n.plot.spec.Samples
		case NodeScene3D:
			for _, m := range n.scene3d.meshes {
				total += (m.spec.USteps + 1) * (m.spec.VSteps + 1)
			}
			for _, cv := range n.scene3d.curves {
				total += cv.spec.Steps + 1
			}
		}
	}
	return total
}

type labEvaluator struct {
	lab              *CompiledLab
	env              *EvalEnv
	vals             map[string]Value
	anyScriptPending bool
	sampleScale      float64
	remainingBudget  int
	addDiag          func(sev Severity, tag, attr, msg string, offset int)
}

func (ev *labEvaluator) checkExprReady(ce *CompiledExpr, staticPending bool, tag, attr string, offset int) bool {
	if staticPending || ce == nil {
		return false
	}
	missing := ce.MissingVars(ev.env)
	if len(missing) == 0 {
		return true
	}
	if !ev.lab.Streaming && !ev.anyScriptPending {
		ev.addDiag(SeverityError, tag, attr, fmt.Sprintf("undeclared identifier %q", missing[0]), offset)
	}
	return false
}

func (ev *labEvaluator) evalSegments(segs []compiledSegment, tag string, offset int) (string, bool) {
	if len(segs) == 0 {
		return "", false
	}
	var sb strings.Builder
	pending := false
	for _, seg := range segs {
		if !seg.isExpr {
			sb.WriteString(seg.lit)
			continue
		}
		if seg.singleVarSlot >= 0 && seg.singleVarSlot < len(ev.env.HasString) && ev.env.HasString[seg.singleVarSlot] {
			sb.WriteString(ev.env.Strings[seg.singleVarSlot])
			continue
		}
		if !ev.checkExprReady(seg.expr, seg.pending, tag, "expr", offset) {
			pending = true
			if !ev.lab.Streaming {
				sb.WriteString("—")
			}
			continue
		}
		val := seg.expr.Eval(ev.env)
		if math.IsNaN(val) || math.IsInf(val, 0) {
			sb.WriteString("—")
		} else {
			sb.WriteString(FormatScalar(val))
		}
	}
	return sb.String(), pending
}

func (ev *labEvaluator) takeBudget(want int, minFloor int) int {
	if ev.remainingBudget <= 0 {
		return 0
	}
	if want < minFloor {
		want = minFloor
	}
	if want > ev.remainingBudget {
		want = ev.remainingBudget
	}
	ev.remainingBudget -= want
	return want
}

func (ev *labEvaluator) evalNodes(nodes []compiledNode, root *EvaluatedLab) []EvalNode {
	var out []EvalNode
	for _, n := range nodes {
		switch n.kind {
		case NodeRow:
			er := &EvalRow{
				Gap:      n.row.gap,
				Children: ev.evalNodes(n.row.children, root),
			}
			out = append(out, EvalNode{Kind: NodeRow, Row: er})

		case NodeTabs:
			activeID := n.tabs.spec.Value
			if v, ok := ev.vals[n.tabs.spec.Name]; ok && v.AsString() != "" {
				activeID = v.AsString()
			}
			et := &EvalTabs{
				Name:     n.tabs.spec.Name,
				ActiveID: activeID,
			}
			for _, tb := range n.tabs.tabs {
				et.Tabs = append(et.Tabs, EvalTab{
					ID:       tb.id,
					Title:    tb.title,
					Active:   tb.id == activeID,
					Children: ev.evalNodes(tb.children, root),
				})
			}
			out = append(out, EvalNode{Kind: NodeTabs, Tabs: et})

		case NodeControl:
			ctrl := *n.control
			v := ctrl.DefaultValue()
			if cur, ok := ev.vals[ctrl.Name]; ok {
				v = cur
			}
			ec := &EvalControl{
				Kind:      ctrl.Kind,
				Spec:      ctrl,
				Value:     v,
				Formatted: formatControlDisplay(v, ctrl.Unit),
			}
			out = append(out, EvalNode{Kind: NodeControl, Control: ec})

		case NodePreset:
			pr := *n.preset
			out = append(out, EvalNode{Kind: NodePreset, Preset: &pr})

		case NodeValue:
			evVal := ev.evalValueNode(n.value)
			if evVal.Pending {
				root.Pending = true
			}
			root.Readouts = append(root.Readouts, evVal)
			vCopy := evVal
			out = append(out, EvalNode{Kind: NodeValue, Value: &vCopy})

		case NodeText:
			txt, segPending := ev.evalSegments(n.text.segments, "text", n.text.spec.Offset)
			isPending := n.text.pending || segPending
			if isPending {
				root.Pending = true
			}
			et := EvalText{Text: txt, Pending: isPending, Offset: n.text.spec.Offset}
			root.Texts = append(root.Texts, et)
			tCopy := et
			out = append(out, EvalNode{Kind: NodeText, Text: &tCopy})

		case NodePlot:
			ep := ev.evalPlotNode(n.plot)
			if ep.Pending {
				root.Pending = true
			}
			root.Plots = append(root.Plots, ep)
			pCopy := ep
			out = append(out, EvalNode{Kind: NodePlot, Plot: &pCopy})

		case NodeDiagram:
			ed := ev.evalDiagramNode(n.diagram)
			if ed.Pending {
				root.Pending = true
			}
			root.Diagrams = append(root.Diagrams, ed)
			dCopy := ed
			out = append(out, EvalNode{Kind: NodeDiagram, Diagram: &dCopy})

		case NodeScene3D:
			es := ev.evalScene3DNode(n.scene3d)
			if es.Pending {
				root.Pending = true
			}
			root.Scenes3D = append(root.Scenes3D, es)
			sCopy := es
			out = append(out, EvalNode{Kind: NodeScene3D, Scene3D: &sCopy})

		case NodeCallout:
			spec := n.callout.spec
			if spec.When != "" {
				if !ev.checkExprReady(n.callout.when, n.callout.pending, "callout", "when", spec.Offset) ||
					!isTruthy(n.callout.when.Eval(ev.env)) {
					placeholder := EvalCallout{Offset: spec.Offset}
					out = append(out, EvalNode{Kind: NodeCallout, Callout: &placeholder})
					continue
				}
			}
			txt, segPending := ev.evalSegments(n.callout.segments, "callout", spec.Offset)
			ec := EvalCallout{
				Text:    strings.TrimSpace(txt),
				Anchor:  spec.Anchor,
				Tone:    spec.Tone,
				Pending: spec.Text.Pending || segPending,
				Offset:  spec.Offset,
			}
			if ec.Pending {
				root.Pending = true
			}
			root.Callouts = append(root.Callouts, ec)
			out = append(out, EvalNode{Kind: NodeCallout, Callout: &ec})
		}
	}
	return out
}

func (ev *labEvaluator) evalValueNode(cv *compiledValue) EvalValue {
	digits := cv.spec.Digits
	if !cv.spec.HasDigits {
		digits = 2
	}
	ready := ev.checkExprReady(cv.expr, cv.pending, "value", "value", cv.spec.Offset)
	if !ready {
		return EvalValue{
			Label:      cv.spec.Label,
			Raw:        math.NaN(),
			Valid:      false,
			Pending:    true,
			Unit:       cv.spec.Unit,
			Digits:     digits,
			Tone:       cv.spec.Tone,
			NumberText: "—",
			Formatted:  "—",
			Offset:     cv.spec.Offset,
		}
	}
	raw := cv.expr.Eval(ev.env)
	valid := isFinite(raw)
	if !valid {
		return EvalValue{
			Label:      cv.spec.Label,
			Raw:        raw,
			Valid:      false,
			Pending:    false,
			Unit:       cv.spec.Unit,
			Digits:     digits,
			Tone:       cv.spec.Tone,
			NumberText: "—",
			Formatted:  "—",
			Offset:     cv.spec.Offset,
		}
	}
	numTxt := FormatDigits(raw, digits)
	return EvalValue{
		Label:      cv.spec.Label,
		Raw:        raw,
		Valid:      true,
		Pending:    false,
		Unit:       cv.spec.Unit,
		Digits:     digits,
		Tone:       cv.spec.Tone,
		NumberText: numTxt,
		Formatted:  numTxt + cv.spec.Unit,
		Offset:     cv.spec.Offset,
	}
}

func (ev *labEvaluator) evalPlotNode(cp *compiledPlot) EvalPlot {
	ep := EvalPlot{
		Title:    cp.spec.Title,
		XLabel:   cp.spec.XLabel,
		YLabel:   cp.spec.YLabel,
		Scale:    cp.spec.Scale,
		Height:   cp.spec.Height,
		AutoYMin: cp.yminExpr == nil,
		AutoYMax: cp.ymaxExpr == nil,
		Pending:  cp.pending,
		Offset:   cp.spec.Offset,
	}
	xMin := 0.0
	xMax := 10.0
	if ev.checkExprReady(cp.fromExpr, false, "plot", "from", cp.spec.Offset) {
		if v := cp.fromExpr.Eval(ev.env); isFinite(v) {
			xMin = v
		}
	} else {
		ep.Pending = true
	}
	if ev.checkExprReady(cp.toExpr, false, "plot", "to", cp.spec.Offset) {
		if v := cp.toExpr.Eval(ev.env); isFinite(v) {
			xMax = v
		}
	} else {
		ep.Pending = true
	}
	xMin, xMax = normalizeAxisSpan(xMin, xMax, 0, 10)
	ep.XMin, ep.XMax = xMin, xMax

	isLog := cp.spec.Scale == "log"
	dataMin := math.Inf(1)
	dataMax := math.Inf(-1)
	observeY := func(y float64) {
		if !isFinite(y) || (isLog && y <= 0) {
			return
		}
		if y < dataMin {
			dataMin = y
		}
		if y > dataMax {
			dataMax = y
		}
	}

	// Save & restore loop variable slot around curve sampling.
	var prevX float64
	var prevXDef bool
	hasXSlot := cp.xSlot >= 0 && cp.xSlot < len(ev.env.Vars)
	if hasXSlot {
		prevX = ev.env.Vars[cp.xSlot]
		prevXDef = ev.env.Defined[cp.xSlot]
	}

	for _, cc := range cp.curves {
		ec := EvalCurve{
			Label:  cc.spec.Label,
			Tone:   cc.spec.Tone,
			Dashed: cc.spec.Dashed,
		}
		// Direct <Script> array series support: <Curve y="ySeries" />
		if arr, isArr := ev.env.Arrays[cc.spec.YExpr]; isArr && len(arr) > 0 {
			var xArr []float64
			if cc.spec.XExpr != "" {
				xArr = ev.env.Arrays[cc.spec.XExpr]
			}
			nPts := ev.takeBudget(len(arr), 1)
			pts := make([]PlotSample, nPts)
			denom := float64(maxInt(1, nPts-1))
			xSpan := xMax - xMin
			for i := 0; i < nPts; i++ {
				x := xMin + xSpan*(float64(i)/denom)
				if i < len(xArr) {
					x = xArr[i]
				}
				y := arr[i]
				valid := isFinite(x) && isFinite(y) && (!isLog || y > 0)
				pts[i] = PlotSample{X: x, Y: y, Valid: valid}
				if valid {
					observeY(y)
				}
			}
			ec.Points = pts
			ep.Curves = append(ep.Curves, ec)
			continue
		}

		yReady := ev.checkExprReady(cc.yExpr, cc.pending, "curve", "y", cc.spec.Offset)
		xReady := cc.xExpr == nil || ev.checkExprReady(cc.xExpr, false, "curve", "x", cc.spec.Offset)
		if !yReady || !xReady {
			ec.Pending = true
			ep.Pending = true
			ep.Curves = append(ep.Curves, ec)
			continue
		}

		wantSamples := cp.spec.Samples
		if ev.sampleScale < 1.0 {
			wantSamples = maxInt(2, int(math.Floor(float64(wantSamples)*ev.sampleScale)))
		}
		nSamples := ev.takeBudget(wantSamples, 2)
		if nSamples < 2 {
			ep.Curves = append(ep.Curves, ec)
			continue
		}
		pts := make([]PlotSample, nSamples)
		denom := float64(nSamples - 1)
		xSpan := xMax - xMin
		if hasXSlot {
			ev.env.Defined[cp.xSlot] = true
		}
		for i := 0; i < nSamples; i++ {
			t := xMin + xSpan*(float64(i)/denom)
			if hasXSlot {
				ev.env.Vars[cp.xSlot] = t
			}
			x := t
			if cc.xExpr != nil {
				x = cc.xExpr.Eval(ev.env)
			}
			y := cc.yExpr.Eval(ev.env)
			valid := isFinite(x) && isFinite(y) && (!isLog || y > 0)
			pts[i] = PlotSample{X: x, Y: y, Valid: valid}
			if valid {
				observeY(y)
			}
		}
		ec.Points = pts
		ep.Curves = append(ep.Curves, ec)
	}

	if hasXSlot {
		ev.env.Vars[cp.xSlot] = prevX
		ev.env.Defined[cp.xSlot] = prevXDef
	}

	for _, pt := range cp.points {
		xr := ev.checkExprReady(pt.xExpr, pt.pending, "point", "x", pt.spec.Offset)
		yr := ev.checkExprReady(pt.yExpr, pt.pending, "point", "y", pt.spec.Offset)
		lbl, lp := ev.evalSegments(pt.segments, "point", pt.spec.Offset)
		if !xr || !yr || lp {
			ep.Pending = true
			ep.Points = append(ep.Points, EvalPlotPoint{Pending: true, Label: lbl, Tone: pt.spec.Tone})
			continue
		}
		x := pt.xExpr.Eval(ev.env)
		y := pt.yExpr.Eval(ev.env)
		valid := isFinite(x) && isFinite(y) && (!isLog || y > 0)
		if valid {
			observeY(y)
		}
		ep.Points = append(ep.Points, EvalPlotPoint{
			X:     x,
			Y:     y,
			Valid: valid,
			Label: lbl,
			Tone:  pt.spec.Tone,
		})
	}

	for _, bs := range cp.bars {
		eb := EvalBars{
			Label: bs.spec.Label,
			Tone:  bs.spec.Tone,
		}
		// Allow <Bars values="ySeries" /> directly referencing a <Script> array!
		if len(bs.spec.ValueExprs) == 1 {
			if arr, isArr := ev.env.Arrays[bs.spec.ValueExprs[0]]; isArr {
				for idx, v := range arr {
					lbl := ""
					if idx < len(bs.spec.Labels) {
						lbl = bs.spec.Labels[idx]
					} else {
						lbl = fmt.Sprintf("#%d", idx+1)
					}
					valid := isFinite(v) && (!isLog || v > 0)
					if valid {
						observeY(v)
						if !isLog {
							observeY(0)
						}
					}
					eb.Items = append(eb.Items, EvalBarItem{Label: lbl, Value: v, Valid: valid})
				}
				ep.Bars = append(ep.Bars, eb)
				continue
			}
		}
		for idx, ce := range bs.exprs {
			lbl := ""
			if idx < len(bs.spec.Labels) {
				lbl = bs.spec.Labels[idx]
			} else {
				lbl = fmt.Sprintf("#%d", idx+1)
			}
			if !ev.checkExprReady(ce, bs.pending, "bars", "values", bs.spec.Offset) {
				eb.Pending = true
				ep.Pending = true
				eb.Items = append(eb.Items, EvalBarItem{Label: lbl, Valid: false})
				continue
			}
			v := ce.Eval(ev.env)
			valid := isFinite(v) && (!isLog || v > 0)
			if valid {
				observeY(v)
				if !isLog {
					observeY(0)
				}
			}
			eb.Items = append(eb.Items, EvalBarItem{Label: lbl, Value: v, Valid: valid})
		}
		ep.Bars = append(ep.Bars, eb)
	}

	// Resolve YMin / YMax safely so downstream .Draw() never divides by zero or NaN.
	yMin, yMax := dataMin, dataMax
	if !isFinite(yMin) || !isFinite(yMax) || yMin > yMax {
		if isLog {
			yMin, yMax = 0.1, 10
		} else {
			yMin, yMax = -1, 1
		}
	} else if yMax > yMin && !isLog {
		if !isFinite(yMax - yMin) {
			yMin = math.Max(yMin, -maxSafeAxisBound)
			yMax = math.Min(yMax, maxSafeAxisBound)
		}
		pad := (yMax - yMin) * 0.05
		if ep.AutoYMin && isFinite(yMin-pad) {
			yMin -= pad
		}
		if ep.AutoYMax && isFinite(yMax+pad) {
			yMax += pad
		}
	}
	if cp.yminExpr != nil {
		if ev.checkExprReady(cp.yminExpr, false, "plot", "ymin", cp.spec.Offset) {
			if v := cp.yminExpr.Eval(ev.env); isFinite(v) && (!isLog || v > 0) {
				yMin = v
			}
		} else {
			ep.Pending = true
		}
	}
	if cp.ymaxExpr != nil {
		if ev.checkExprReady(cp.ymaxExpr, false, "plot", "ymax", cp.spec.Offset) {
			if v := cp.ymaxExpr.Eval(ev.env); isFinite(v) && (!isLog || v > 0) {
				yMax = v
			}
		} else {
			ep.Pending = true
		}
	}
	if isLog {
		if yMin <= 0 {
			yMin = 0.1
		}
		if yMax <= 0 {
			yMax = 10
		}
		if yMin > yMax {
			yMin, yMax = yMax, yMin
		}
		if yMin == yMax {
			if half := yMin * 0.5; half > 0 {
				yMin = half
			}
			if dbl := yMax * 2.0; isFinite(dbl) {
				yMax = dbl
			}
			if yMin == yMax {
				yMin, yMax = 0.1, 10
			}
		}
	} else {
		yMin, yMax = normalizeAxisSpan(yMin, yMax, -1, 1)
	}
	ep.YMin, ep.YMax = yMin, yMax
	return ep
}

func (ev *labEvaluator) evalDiagramNode(cd *compiledDiagram) EvalDiagram {
	ed := EvalDiagram{
		Title:   cd.spec.Title,
		Height:  cd.spec.Height,
		Pending: cd.pending,
		Offset:  cd.spec.Offset,
	}
	x0, x1 := -1.0, 1.0
	if ev.checkExprReady(cd.xLo, false, "diagram", "xrange", cd.spec.Offset) {
		if v := cd.xLo.Eval(ev.env); isFinite(v) {
			x0 = v
		}
	}
	if ev.checkExprReady(cd.xHi, false, "diagram", "xrange", cd.spec.Offset) {
		if v := cd.xHi.Eval(ev.env); isFinite(v) {
			x1 = v
		}
	}
	x0, x1 = normalizeAxisSpan(x0, x1, -1, 1)
	ed.XRange = [2]float64{x0, x1}

	y0, y1 := -1.0, 1.0
	if ev.checkExprReady(cd.yLo, false, "diagram", "yrange", cd.spec.Offset) {
		if v := cd.yLo.Eval(ev.env); isFinite(v) {
			y0 = v
		}
	}
	if ev.checkExprReady(cd.yHi, false, "diagram", "yrange", cd.spec.Offset) {
		if v := cd.yHi.Eval(ev.env); isFinite(v) {
			y1 = v
		}
	}
	y0, y1 = normalizeAxisSpan(y0, y1, -1, 1)
	ed.YRange = [2]float64{y0, y1}

	for _, cp := range cd.prims {
		txt, txtPending := ev.evalSegments(cp.segments, "diagram", cp.spec.Offset)
		strokeW := 1.5
		if cp.widthExpr != nil && ev.checkExprReady(cp.widthExpr, false, "diagram", "width", cp.spec.Offset) {
			if w := cp.widthExpr.Eval(ev.env); isFinite(w) && w > 0 {
				strokeW = w
			}
		}
		ep := EvalDiagramPrimitive{
			Kind:    cp.spec.Kind,
			Pending: cp.pending || txtPending,
			Tone:    cp.spec.Tone,
			Dashed:  cp.spec.Dashed,
			Muted:   cp.spec.Muted,
			Fill:    cp.spec.Fill,
			HasFill: cp.spec.HasFill,
			Width:   strokeW,
			Text:    txt,
		}
		switch cp.spec.Kind {
		case DiagramRect:
			r1 := ev.checkExprReady(cp.xExpr, cp.pending, "rect", "x", cp.spec.Offset)
			r2 := ev.checkExprReady(cp.yExpr, cp.pending, "rect", "y", cp.spec.Offset)
			r3 := ev.checkExprReady(cp.wExpr, cp.pending, "rect", "w", cp.spec.Offset)
			r4 := ev.checkExprReady(cp.hExpr, cp.pending, "rect", "h", cp.spec.Offset)
			if r1 && r2 && r3 && r4 {
				ep.X = cp.xExpr.Eval(ev.env)
				ep.Y = cp.yExpr.Eval(ev.env)
				ep.W = cp.wExpr.Eval(ev.env)
				ep.H = cp.hExpr.Eval(ev.env)
				ep.Valid = isFinite(ep.X) && isFinite(ep.Y) && isFinite(ep.W) && isFinite(ep.H)
			} else {
				ep.Pending = true
			}
		case DiagramLine, DiagramArrow:
			tag := "line"
			if cp.spec.Kind == DiagramArrow {
				tag = "arrow"
			}
			r1 := ev.checkExprReady(cp.x1Expr, cp.pending, tag, "x1", cp.spec.Offset)
			r2 := ev.checkExprReady(cp.y1Expr, cp.pending, tag, "y1", cp.spec.Offset)
			r3 := ev.checkExprReady(cp.x2Expr, cp.pending, tag, "x2", cp.spec.Offset)
			r4 := ev.checkExprReady(cp.y2Expr, cp.pending, tag, "y2", cp.spec.Offset)
			if r1 && r2 && r3 && r4 {
				ep.X1 = cp.x1Expr.Eval(ev.env)
				ep.Y1 = cp.y1Expr.Eval(ev.env)
				ep.X2 = cp.x2Expr.Eval(ev.env)
				ep.Y2 = cp.y2Expr.Eval(ev.env)
				ep.Valid = isFinite(ep.X1) && isFinite(ep.Y1) && isFinite(ep.X2) && isFinite(ep.Y2)
			} else {
				ep.Pending = true
			}
		case DiagramCircle:
			r1 := ev.checkExprReady(cp.cxExpr, cp.pending, "circle", "cx", cp.spec.Offset)
			r2 := ev.checkExprReady(cp.cyExpr, cp.pending, "circle", "cy", cp.spec.Offset)
			r3 := ev.checkExprReady(cp.rExpr, cp.pending, "circle", "r", cp.spec.Offset)
			if r1 && r2 && r3 {
				ep.CX = cp.cxExpr.Eval(ev.env)
				ep.CY = cp.cyExpr.Eval(ev.env)
				ep.R = cp.rExpr.Eval(ev.env)
				ep.Valid = isFinite(ep.CX) && isFinite(ep.CY) && isFinite(ep.R) && ep.R >= 0
			} else {
				ep.Pending = true
			}
		case DiagramArc:
			r1 := ev.checkExprReady(cp.cxExpr, cp.pending, "arc", "cx", cp.spec.Offset)
			r2 := ev.checkExprReady(cp.cyExpr, cp.pending, "arc", "cy", cp.spec.Offset)
			r3 := ev.checkExprReady(cp.rExpr, cp.pending, "arc", "r", cp.spec.Offset)
			r4 := ev.checkExprReady(cp.startExpr, cp.pending, "arc", "start", cp.spec.Offset)
			r5 := ev.checkExprReady(cp.endExpr, cp.pending, "arc", "end", cp.spec.Offset)
			if r1 && r2 && r3 && r4 && r5 {
				ep.CX = cp.cxExpr.Eval(ev.env)
				ep.CY = cp.cyExpr.Eval(ev.env)
				ep.R = cp.rExpr.Eval(ev.env)
				ep.StartDeg = cp.startExpr.Eval(ev.env)
				ep.EndDeg = cp.endExpr.Eval(ev.env)
				ep.Valid = isFinite(ep.CX) && isFinite(ep.CY) && isFinite(ep.R) && ep.R >= 0 &&
					isFinite(ep.StartDeg) && isFinite(ep.EndDeg)
			} else {
				ep.Pending = true
			}
		case DiagramPolygon:
			allReady := len(cp.points) >= 3 && !cp.pending
			allValid := len(cp.points) >= 3
			pts := make([][2]float64, 0, len(cp.points))
			for _, pair := range cp.points {
				rx := ev.checkExprReady(pair[0], cp.pending, "polygon", "points", cp.spec.Offset)
				ry := ev.checkExprReady(pair[1], cp.pending, "polygon", "points", cp.spec.Offset)
				if !rx || !ry {
					allReady = false
					break
				}
				xv := pair[0].Eval(ev.env)
				yv := pair[1].Eval(ev.env)
				if !isFinite(xv) || !isFinite(yv) {
					allValid = false
				}
				pts = append(pts, [2]float64{xv, yv})
			}
			if allReady {
				ep.Points = pts
				ep.Valid = allValid
			} else {
				ep.Pending = true
			}
		case DiagramLabel:
			r1 := ev.checkExprReady(cp.xExpr, cp.pending, "label", "x", cp.spec.Offset)
			r2 := ev.checkExprReady(cp.yExpr, cp.pending, "label", "y", cp.spec.Offset)
			if r1 && r2 && !ep.Pending {
				ep.X = cp.xExpr.Eval(ev.env)
				ep.Y = cp.yExpr.Eval(ev.env)
				ep.Valid = isFinite(ep.X) && isFinite(ep.Y)
			} else {
				ep.Pending = true
			}
		}
		if ep.Pending {
			ed.Pending = true
		}
		ed.Primitives = append(ed.Primitives, ep)
	}
	return ed
}

func (ev *labEvaluator) evalScene3DNode(cs *compiledScene3D) EvalScene3D {
	es := EvalScene3D{
		ID:        cs.spec.ID,
		Title:     cs.spec.Title,
		Azimuth:   cs.spec.Azimuth,
		Elevation: cs.spec.Elevation,
		Height:    cs.spec.Height,
		Pending:   cs.pending,
		Offset:    cs.spec.Offset,
	}

	// 1. Meshes
	for _, cm := range cs.meshes {
		em := EvalMesh3D{
			Label:     cm.spec.Label,
			Tone:      cm.spec.Tone,
			Wireframe: cm.spec.Wireframe,
		}
		rU0 := ev.checkExprReady(cm.uLo, cm.pending, "mesh3d", "u", cm.spec.Offset)
		rU1 := ev.checkExprReady(cm.uHi, cm.pending, "mesh3d", "u", cm.spec.Offset)
		rV0 := ev.checkExprReady(cm.vLo, cm.pending, "mesh3d", "v", cm.spec.Offset)
		rV1 := ev.checkExprReady(cm.vHi, cm.pending, "mesh3d", "v", cm.spec.Offset)
		rX := ev.checkExprReady(cm.xExpr, cm.pending, "mesh3d", "x", cm.spec.Offset)
		rY := ev.checkExprReady(cm.yExpr, cm.pending, "mesh3d", "y", cm.spec.Offset)
		rZ := ev.checkExprReady(cm.zExpr, cm.pending, "mesh3d", "z", cm.spec.Offset)
		if !(rU0 && rU1 && rV0 && rV1 && rX && rY && rZ) {
			em.Pending = true
			es.Pending = true
			es.Meshes = append(es.Meshes, em)
			continue
		}
		u0, u1 := cm.uLo.Eval(ev.env), cm.uHi.Eval(ev.env)
		v0, v1 := cm.vLo.Eval(ev.env), cm.vHi.Eval(ev.env)
		if !isFinite(u0) || !isFinite(u1) || !isFinite(v0) || !isFinite(v1) {
			es.Meshes = append(es.Meshes, em)
			continue
		}
		if !isFinite(u1 - u0) {
			u0 = math.Max(math.Min(u0, maxSafeAxisBound), -maxSafeAxisBound)
			u1 = math.Max(math.Min(u1, maxSafeAxisBound), -maxSafeAxisBound)
		}
		if !isFinite(v1 - v0) {
			v0 = math.Max(math.Min(v0, maxSafeAxisBound), -maxSafeAxisBound)
			v1 = math.Max(math.Min(v1, maxSafeAxisBound), -maxSafeAxisBound)
		}

		uSteps := cm.spec.USteps
		vSteps := cm.spec.VSteps
		if ev.sampleScale < 1.0 {
			dimScale := math.Sqrt(ev.sampleScale)
			uSteps = maxInt(2, int(math.Floor(float64(uSteps)*dimScale)))
			vSteps = maxInt(2, int(math.Floor(float64(vSteps)*dimScale)))
		}
		for (uSteps+1)*(vSteps+1) > ev.remainingBudget && (uSteps > 2 || vSteps > 2) {
			if uSteps >= vSteps && uSteps > 2 {
				uSteps--
			} else if vSteps > 2 {
				vSteps--
			} else {
				break
			}
		}
		needVerts := (uSteps + 1) * (vSteps + 1)
		if needVerts > ev.remainingBudget {
			es.Meshes = append(es.Meshes, em)
			continue
		}
		ev.remainingBudget -= needVerts

		rows := uSteps + 1
		cols := vSteps + 1
		verts := make([]Point3DSample, rows*cols)

		var prevU, prevV float64
		var prevUDef, prevVDef bool
		hasU := cm.uSlot >= 0 && cm.uSlot < len(ev.env.Vars)
		hasV := cm.vSlot >= 0 && cm.vSlot < len(ev.env.Vars)
		if hasU {
			prevU, prevUDef = ev.env.Vars[cm.uSlot], ev.env.Defined[cm.uSlot]
			ev.env.Defined[cm.uSlot] = true
		}
		if hasV {
			prevV, prevVDef = ev.env.Vars[cm.vSlot], ev.env.Defined[cm.vSlot]
			ev.env.Defined[cm.vSlot] = true
		}

		uDenom := float64(uSteps)
		vDenom := float64(vSteps)
		uSpan := u1 - u0
		vSpan := v1 - v0
		for i := 0; i <= uSteps; i++ {
			uVal := u0 + uSpan*(float64(i)/uDenom)
			if hasU {
				ev.env.Vars[cm.uSlot] = uVal
			}
			rowBase := i * cols
			for j := 0; j <= vSteps; j++ {
				vVal := v0 + vSpan*(float64(j)/vDenom)
				if hasV {
					ev.env.Vars[cm.vSlot] = vVal
				}
				xv := cm.xExpr.Eval(ev.env)
				yv := cm.yExpr.Eval(ev.env)
				zv := cm.zExpr.Eval(ev.env)
				verts[rowBase+j] = Point3DSample{
					X:     xv,
					Y:     yv,
					Z:     zv,
					Valid: isFinite(xv) && isFinite(yv) && isFinite(zv),
				}
			}
		}

		if hasU {
			ev.env.Vars[cm.uSlot], ev.env.Defined[cm.uSlot] = prevU, prevUDef
		}
		if hasV {
			ev.env.Vars[cm.vSlot], ev.env.Defined[cm.vSlot] = prevV, prevVDef
		}

		em.USteps = uSteps
		em.VSteps = vSteps
		em.Rows = rows
		em.Cols = cols
		em.Vertices = verts
		es.Meshes = append(es.Meshes, em)
	}

	// 2. Curve3D
	for _, cc := range cs.curves {
		ec := EvalCurve3D{
			Label:  cc.spec.Label,
			Tone:   cc.spec.Tone,
			Dashed: cc.spec.Dashed,
		}
		rt0 := ev.checkExprReady(cc.tLo, cc.pending, "curve3d", "t", cc.spec.Offset)
		rt1 := ev.checkExprReady(cc.tHi, cc.pending, "curve3d", "t", cc.spec.Offset)
		rx := ev.checkExprReady(cc.xExpr, cc.pending, "curve3d", "x", cc.spec.Offset)
		ry := ev.checkExprReady(cc.yExpr, cc.pending, "curve3d", "y", cc.spec.Offset)
		rz := ev.checkExprReady(cc.zExpr, cc.pending, "curve3d", "z", cc.spec.Offset)
		if !(rt0 && rt1 && rx && ry && rz) {
			ec.Pending = true
			es.Pending = true
			es.Curves = append(es.Curves, ec)
			continue
		}
		t0, t1 := cc.tLo.Eval(ev.env), cc.tHi.Eval(ev.env)
		if !isFinite(t0) || !isFinite(t1) {
			es.Curves = append(es.Curves, ec)
			continue
		}
		if !isFinite(t1 - t0) {
			t0 = math.Max(math.Min(t0, maxSafeAxisBound), -maxSafeAxisBound)
			t1 = math.Max(math.Min(t1, maxSafeAxisBound), -maxSafeAxisBound)
		}
		steps := cc.spec.Steps
		if ev.sampleScale < 1.0 {
			steps = maxInt(2, int(math.Floor(float64(steps)*ev.sampleScale)))
		}
		nPts := ev.takeBudget(steps+1, 2)
		if nPts < 2 {
			es.Curves = append(es.Curves, ec)
			continue
		}
		var prevT float64
		var prevTDef bool
		hasT := cc.tSlot >= 0 && cc.tSlot < len(ev.env.Vars)
		if hasT {
			prevT, prevTDef = ev.env.Vars[cc.tSlot], ev.env.Defined[cc.tSlot]
			ev.env.Defined[cc.tSlot] = true
		}
		pts := make([]Point3DSample, nPts)
		denom := float64(nPts - 1)
		tSpan := t1 - t0
		for i := 0; i < nPts; i++ {
			tv := t0 + tSpan*(float64(i)/denom)
			if hasT {
				ev.env.Vars[cc.tSlot] = tv
			}
			xv := cc.xExpr.Eval(ev.env)
			yv := cc.yExpr.Eval(ev.env)
			zv := cc.zExpr.Eval(ev.env)
			pts[i] = Point3DSample{
				X:     xv,
				Y:     yv,
				Z:     zv,
				Valid: isFinite(xv) && isFinite(yv) && isFinite(zv),
			}
		}
		if hasT {
			ev.env.Vars[cc.tSlot], ev.env.Defined[cc.tSlot] = prevT, prevTDef
		}
		ec.Points = pts
		es.Curves = append(es.Curves, ec)
	}

	// 3. Point3D
	for _, pt := range cs.points {
		rx := ev.checkExprReady(pt.xExpr, pt.pending, "point3d", "x", pt.spec.Offset)
		ry := ev.checkExprReady(pt.yExpr, pt.pending, "point3d", "y", pt.spec.Offset)
		rz := ev.checkExprReady(pt.zExpr, pt.pending, "point3d", "z", pt.spec.Offset)
		lbl, lp := ev.evalSegments(pt.segments, "point3d", pt.spec.Offset)
		if !(rx && ry && rz) || lp {
			es.Pending = true
			es.Points = append(es.Points, EvalPoint3D{Pending: true, Label: lbl, Tone: pt.spec.Tone})
			continue
		}
		xv, yv, zv := pt.xExpr.Eval(ev.env), pt.yExpr.Eval(ev.env), pt.zExpr.Eval(ev.env)
		es.Points = append(es.Points, EvalPoint3D{
			X:     xv,
			Y:     yv,
			Z:     zv,
			Valid: isFinite(xv) && isFinite(yv) && isFinite(zv),
			Label: lbl,
			Tone:  pt.spec.Tone,
		})
	}

	// 4. Arrow3D
	for _, ar := range cs.arrows {
		r1 := ev.checkExprReady(ar.x1Expr, ar.pending, "arrow3d", "x1", ar.spec.Offset)
		r2 := ev.checkExprReady(ar.y1Expr, ar.pending, "arrow3d", "y1", ar.spec.Offset)
		r3 := ev.checkExprReady(ar.z1Expr, ar.pending, "arrow3d", "z1", ar.spec.Offset)
		r4 := ev.checkExprReady(ar.x2Expr, ar.pending, "arrow3d", "x2", ar.spec.Offset)
		r5 := ev.checkExprReady(ar.y2Expr, ar.pending, "arrow3d", "y2", ar.spec.Offset)
		r6 := ev.checkExprReady(ar.z2Expr, ar.pending, "arrow3d", "z2", ar.spec.Offset)
		lbl, lp := ev.evalSegments(ar.segments, "arrow3d", ar.spec.Offset)
		if !(r1 && r2 && r3 && r4 && r5 && r6) || lp {
			es.Pending = true
			es.Arrows = append(es.Arrows, EvalArrow3D{Pending: true, Label: lbl, Tone: ar.spec.Tone, Dashed: ar.spec.Dashed})
			continue
		}
		x1, y1, z1 := ar.x1Expr.Eval(ev.env), ar.y1Expr.Eval(ev.env), ar.z1Expr.Eval(ev.env)
		x2, y2, z2 := ar.x2Expr.Eval(ev.env), ar.y2Expr.Eval(ev.env), ar.z2Expr.Eval(ev.env)
		es.Arrows = append(es.Arrows, EvalArrow3D{
			X1:     x1,
			Y1:     y1,
			Z1:     z1,
			X2:     x2,
			Y2:     y2,
			Z2:     z2,
			Valid:  isFinite(x1) && isFinite(y1) && isFinite(z1) && isFinite(x2) && isFinite(y2) && isFinite(z2),
			Label:  lbl,
			Tone:   ar.spec.Tone,
			Dashed: ar.spec.Dashed,
		})
	}

	return es
}

func formatControlDisplay(v Value, unit string) string {
	return v.AsString() + unit
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

const maxSafeAxisBound = 1e150

func normalizeAxisSpan(lo, hi, defLo, defHi float64) (float64, float64) {
	if !isFinite(lo) || !isFinite(hi) {
		return defLo, defHi
	}
	if lo > hi {
		lo, hi = hi, lo
	}
	if !isFinite(hi - lo) {
		lo = math.Max(lo, -maxSafeAxisBound)
		hi = math.Min(hi, maxSafeAxisBound)
		if lo > hi {
			lo, hi = -maxSafeAxisBound, maxSafeAxisBound
		}
	}
	if lo == hi {
		delta := math.Abs(lo) * 0.1
		if delta == 0 {
			delta = 1
		}
		if !isFinite(delta) || !isFinite(lo-delta) || !isFinite(hi+delta) {
			clamped := math.Max(math.Min(lo, maxSafeAxisBound), -maxSafeAxisBound)
			d := math.Abs(clamped) * 0.1
			if d == 0 {
				d = 1
			}
			return clamped - d, clamped + d
		}
		return lo - delta, hi + delta
	}
	return lo, hi
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
