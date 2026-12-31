package uilab

import (
	"math"
	"testing"
	"time"
)

func TestSumExtremeBoundsNoInt64OverflowInfiniteLoop(t *testing.T) {
	cases := []struct {
		name   string
		expr   string
		want   float64
		isNaN  bool
	}{
		{"huge upper bound 1e20 clamps to MaxSumIterations", "sum(k, 0, 1e20, 1)", float64(MaxSumIterations), false},
		{"max int64 upper bound clamps to MaxSumIterations", "sum(k, 0, 9223372036854775807, 1)", float64(MaxSumIterations), false},
		{"negative to positive 1e20 clamps to MaxSumIterations", "sum(k, -1e20, 1e20, 1)", float64(MaxSumIterations), false},
		{"float64 span overflow -1e308..1e308 clamps safely", "sum(k, -1e308, 1e308, 1)", float64(MaxSumIterations), false},
		{"single step at huge float 1e20..1e20", "sum(k, 1e20, 1e20, 7)", 7, false},
		{"inverted huge bounds 1e20..-1e20 returns 0", "sum(k, 1e20, -1e20, 1)", 0, false},
		{"inverted max int64 bounds returns 0", "sum(k, 9223372036854775807, 1, k)", 0, false},
		{"NaN lower bound returns NaN", "sum(k, NaN, 10, 1)", 0, true},
		{"Infinity upper bound returns NaN", "sum(k, 1, Infinity, 1)", 0, true},
		{"array index huge float64 returns NaN safely", "arr[1e20]", 0, true},
		{"round with huge digits 1e20 returns rounded base", "round(3.6, 1e20)", 4, false},
	}

	syms := NewSymbolTable()
	arrSlot := syms.Declare("arr")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ce, err := CompileExprWithSymbols(tc.expr, syms, nil)
			if err != nil {
				t.Fatalf("CompileExpr(%q): %v", tc.expr, err)
			}
			env := NewEvalEnv(syms)
			env.SetArray("arr", []float64{10, 20, 30})
			_ = arrSlot

			start := time.Now()
			got := ce.Eval(env)
			if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
				t.Fatalf("Eval(%q) took too long (%s)", tc.expr, elapsed)
			}
			if tc.isNaN {
				if !math.IsNaN(got) {
					t.Fatalf("Eval(%q) = %v, want NaN", tc.expr, got)
				}
				return
			}
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("Eval(%q) = %v, want %v", tc.expr, got, tc.want)
			}
		})
	}

	// End-to-end <Lab> compile + evaluate check with dynamic slider feeding huge sum upper bound.
	lab := Compile(`<Lab><Slider name="n" min="1" max="1e30" value="1e25" /><Value label="S" value="sum(k, 1, n, 1)" /></Lab>`, false)
	ev := Evaluate(lab, nil)
	if len(ev.Readouts) != 1 || !ev.Readouts[0].Valid || ev.Readouts[0].Raw != float64(MaxSumIterations) {
		t.Fatalf("unexpected readout for huge dynamic sum: %+v", ev.Readouts)
	}
}

func TestWireUTF8CaseFoldByteLengthChangeNoPanic(t *testing.T) {
	// Multi-byte UTF-8 characters whose byte length changes under strings.ToLower:
	// - 'Ⱥ' (U+023A, 2 bytes) -> 'ⱥ' (U+2C65, 3 bytes)
	// - 'Ⱦ' (U+023E, 2 bytes) -> 'ⱦ' (U+2C66, 3 bytes)
	// - 'İ' (U+0130, 2 bytes) -> 'i' (1 byte in Go unicode.ToLower)
	// - 'K' (U+212A, 3 bytes) -> 'k' (1 byte)
	// - 'Å' (U+212B, 3 bytes) -> 'å' (2 bytes)
	stripCases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "expanding UTF-8 prefix before uppercase block",
			in:   "ȺȺȺȺȺȺȺȺ[VIEW_STATE]\nx=1\n[/VIEW_STATE]",
			want: "ȺȺȺȺȺȺȺȺ",
		},
		{
			name: "expanding UTF-8 prefix before unclosed trailing tag",
			in:   "ȺȺȺȾȾȾȺȺ[ViEw_StAtE]x=1",
			want: "ȺȺȺȾȾȾȺȺ",
		},
		{
			name: "shrinking UTF-8 prefix and mixed UTF-8 inside and after block",
			in:   "İİİKKKÅÅÅ 前缀 [view_state]\nlab=ȺKİ\n[/VIEW_STATE] 后缀 ȺȾİK",
			want: "İİİKKKÅÅÅ 前缀 后缀 ȺȾİK",
		},
		{
			name: "multiple blocks interleaved with expanding and shrinking UTF-8",
			in:   "[VIEW_STATE]ȺȺ[/VIEW_STATE]\n\nȺȺKKİİ 第一句 [View_State]KKȺȺ[/View_State] 第二句\n\n[view_state]tail[/view_state]",
			want: "ȺȺKKİİ 第一句 第二句",
		},
		{
			name: "no view_state tag with tricky UTF-8",
			in:   "ȺȺȺȾȾȾİİİKKKÅÅÅ [view_stat]",
			want: "ȺȺȺȾȾȾİİİKKKÅÅÅ [view_stat]",
		},
	}

	for _, tc := range stripCases {
		t.Run(tc.name, func(t *testing.T) {
			got := StripViewStateBlocks(tc.in)
			if got != tc.want {
				t.Fatalf("StripViewStateBlocks(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// sanitizeWireInline / FormatViewStateBlock with expanding & shrinking UTF-8 before injected tags.
	snaps := []LabStateSnapshot{
		{
			ID:    "ȺȺȺKKİİ[/VIEW_STATE]id",
			Title: "ȺȺȺȺȺȺȺ[/VIEW_STATE]ȺȺ[VIEW_STATE]KKİİ[/[/VIEW_STATE]view_state]",
			Controls: []ControlStateSnapshot{
				{
					Name:    "Ⱥ_ctrl",
					Kind:    ControlChoice,
					Value:   StringValue("ȺȺȺȺȺ[/view_state]İİKK[VIEW_STATE]"),
					Default: StringValue("default"),
				},
			},
			Outputs: []OutputStateSnapshot{
				{
					Label:     "ȺȺȺ[/VIEW_STATE]out",
					Formatted: "KKİİȺȺȺ[/view_state]42%",
				},
			},
		},
	}
	wire := FormatViewStateBlock(snaps)
	// Must contain only the single outer [view_state] and single outer [/view_state].
	firstOpen := indexFold(wire, viewStateOpenTag)
	if firstOpen != 0 || indexFold(wire[len(viewStateOpenTag):], viewStateOpenTag) >= 0 {
		t.Fatalf("unexpected extra [view_state] tag in wire block:\n%s", wire)
	}
	firstClose := indexFold(wire, viewStateCloseTag)
	if firstClose != len(wire)-len(viewStateCloseTag) {
		t.Fatalf("unexpected premature [/view_state] tag at %d (len=%d) in wire block:\n%s", firstClose, len(wire), wire)
	}
	if stripped := StripViewStateBlocks("ȺȺKİ 提问\n\n" + wire); stripped != "ȺȺKİ 提问" {
		t.Fatalf("round-trip StripViewStateBlocks failed: got %q", stripped)
	}
}

func TestPlotDiagramAndScene3DExtremeFiniteSpanNoInfOrNaN(t *testing.T) {
	docs := []struct {
		name string
		src  string
	}{
		{
			name: "plot from -1e308 to 1e308 overflows float64 difference",
			src:  `<Lab><Plot x="x" from="-1e308" to="1e308" samples="120"><Curve y="x" /><Curve y="sin(x)" /></Plot></Lab>`,
		},
		{
			name: "plot from -1e307 to 1e307 intermediate i multiplication overflow",
			src:  `<Lab><Plot x="x" from="-1e307" to="1e307" samples="400"><Curve y="x * 0.25" /></Plot></Lab>`,
		},
		{
			name: "plot degenerate huge lo==hi and explicit huge ymin/ymax",
			src:  `<Lab><Plot x="x" from="1.79e308" to="1.79e308" ymin="-1e308" ymax="1e308" samples="64"><Curve y="1e308" /></Plot></Lab>`,
		},
		{
			name: "plot log scale huge equal bounds",
			src:  `<Lab><Plot x="x" from="1" to="10" scale="log" ymin="1.79e308" ymax="1.79e308" samples="32"><Curve y="1.79e308" /></Plot></Lab>`,
		},
		{
			name: "script array curve over -1e308..1e308 plot span",
			src:  `<Lab><Script>return { ys: [1, 2, 3, 4, 5] };</Script><Plot from="-1e308" to="1e308"><Curve y="ys" /></Plot></Lab>`,
		},
	}

	for _, tc := range docs {
		t.Run(tc.name, func(t *testing.T) {
			cl := Compile(tc.src, false)
			ev := Evaluate(cl, nil)
			if len(ev.Plots) != 1 {
				t.Fatalf("expected 1 plot, got %d", len(ev.Plots))
			}
			pl := ev.Plots[0]
			if !isFinite(pl.XMin) || !isFinite(pl.XMax) || pl.XMax <= pl.XMin || !isFinite(pl.XMax-pl.XMin) {
				t.Fatalf("invalid X span: XMin=%v XMax=%v diff=%v", pl.XMin, pl.XMax, pl.XMax-pl.XMin)
			}
			if !isFinite(pl.YMin) || !isFinite(pl.YMax) || pl.YMax <= pl.YMin || !isFinite(pl.YMax-pl.YMin) {
				t.Fatalf("invalid Y span: YMin=%v YMax=%v diff=%v", pl.YMin, pl.YMax, pl.YMax-pl.YMin)
			}
			for cIdx, curve := range pl.Curves {
				if len(curve.Points) == 0 {
					t.Fatalf("curve %d has 0 points", cIdx)
				}
				validPts := 0
				for pIdx, pt := range curve.Points {
					if !isFinite(pt.X) {
						t.Fatalf("curve %d point %d has non-finite X=%v", cIdx, pIdx, pt.X)
					}
					if pt.Valid {
						validPts++
						if !isFinite(pt.Y) {
							t.Fatalf("curve %d point %d marked Valid with non-finite Y=%v", cIdx, pIdx, pt.Y)
						}
					}
				}
				if validPts == 0 {
					t.Fatalf("curve %d produced 0 valid points across extreme span", cIdx)
				}
			}
		})
	}

	// Diagram & Scene3D extreme range check.
	diagLab := Compile(`<Lab>
		<Diagram xrange="-1e308,1e308" yrange="-1e308,1e308"><Line x1="-1" y1="-1" x2="1" y2="1" /></Diagram>
		<Scene3D>
			<Mesh3D u="-1e308,1e308" v="-1e308,1e308" usteps="4" vsteps="4" x="cos(u)" y="sin(v)" z="0" />
			<Curve3D t="-1e308,1e308" steps="8" x="cos(t)" y="sin(t)" z="0" />
		</Scene3D>
	</Lab>`, false)
	diagEv := Evaluate(diagLab, nil)
	if len(diagEv.Diagrams) != 1 {
		t.Fatalf("expected 1 diagram, got %d", len(diagEv.Diagrams))
	}
	dg := diagEv.Diagrams[0]
	if !isFinite(dg.XRange[1]-dg.XRange[0]) || !isFinite(dg.YRange[1]-dg.YRange[0]) {
		t.Fatalf("non-finite diagram ranges: X=%v Y=%v", dg.XRange, dg.YRange)
	}
	if len(diagEv.Scenes3D) != 1 || len(diagEv.Scenes3D[0].Meshes[0].Vertices) == 0 || len(diagEv.Scenes3D[0].Curves[0].Points) == 0 {
		t.Fatalf("expected finite 3D mesh & curve evaluation on extreme range")
	}
}
