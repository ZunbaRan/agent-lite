package mathtex

import (
	"image"
	"math"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	mdparser "github.com/egoist/mygo/ui/markdown/parser"
)

// realFormulas covers 48 real textbook derivations, ReadOS & Pi Readex formulas,
// optics, AgX color science, differential geometry, functional analysis, quantum mechanics,
// matrices, piecewise cases, aligned derivations, and STEM operators.
var realFormulas = []struct {
	name string
	tex  string
}{
	// --- ReadOS & Pi Readex flagship formulas from specification ---
	{"RiemannianMetric", `g_p : T_p M \times T_p M \longrightarrow \mathbb{R}`},
	{"HyperbolicMatrixMetric", `G = \frac{1}{\cosh^2 s} \begin{pmatrix} 1+k^2 & k \\ k & 1 \end{pmatrix}`},
	{"OperatorNormConvergence", `\|(A - A_n) f\|_2 \le (1/2n)\|f\|_2 \to 0`},
	{"RenderingEquationIntegral", `\int_\Omega f_r(\omega_i, \omega_o) L_i \cos\theta_i \, d\omega_i`},
	{"LagrangianKineticEnergy", `K = \frac{m}{2\cosh^2 s}[\dot{s}^2 + (\dot{\phi} + k\dot{s})^2]`},

	// --- Fresnel Optics & Electromagnetism ---
	{"FresnelRs", `R_s = \left| \frac{n_1 \cos\theta_i - n_2 \cos\theta_t}{n_1 \cos\theta_i + n_2 \cos\theta_t} \right|^2`},
	{"FresnelRp", `R_p = \left| \frac{n_1 \cos\theta_t - n_2 \cos\theta_i}{n_1 \cos\theta_t + n_2 \cos\theta_i} \right|^2`},
	{"SnellsLaw", `n_1 \sin\theta_i = n_2 \sin\theta_t`},
	{"BrewsterAngle", `\theta_B = \arctan\left(\frac{n_2}{n_1}\right)`},
	{"SchlickApprox", `R(\theta) = R_0 + (1 - R_0)(1 - \cos\theta)^5, \quad R_0 = \left(\frac{n_1 - n_2}{n_1 + n_2}\right)^2`},
	{"TotalInternalReflection", `\theta_c = \arcsin\left(\frac{n_2}{n_1}\right), \quad n_1 > n_2`},

	// --- AgX Log Maps & Colorimetry ---
	{"AgXLog2Map", `x_{\mathrm{log}} = \operatorname{clamp}\left(\frac{\log_2(E / E_0) - \mathrm{minEV}}{\mathrm{maxEV} - \mathrm{minEV}}, 0, 1\right)`},
	{"AgXInsetMatrix", `\begin{bmatrix} R' \\ G' \\ B' \end{bmatrix} = \begin{bmatrix} 1 - \alpha & \alpha/2 & \alpha/2 \\ \alpha/2 & 1 - \alpha & \alpha/2 \\ \alpha/2 & \alpha/2 & 1 - \alpha \end{bmatrix} \begin{bmatrix} R \\ G \\ B \end{bmatrix}`},
	{"AgXSigmoidShoulder", `S(x) = \frac{x^p}{(x^{p \cdot s} + k)^{1/s}}`},

	// --- Fractions, Binomials, Nested Fractions, Radicals ---
	{"DisplayAndTextFractions", `\dfrac{a+b}{c+d} + \tfrac{1}{2} - \frac{\frac{x}{y} + 1}{\frac{u}{v} - 1}`},
	{"BinomialTheorem", `(x + y)^n = \sum_{k=0}^n \binom{n}{k} x^{n-k} y^k`},
	{"QuadraticFormula", `x = \frac{-b \pm \sqrt{b^2 - 4ac}}{2a}`},
	{"NthRoots", `\sqrt[3]{x^2 + y^2} + \sqrt[n]{\frac{1 + \varepsilon}{1 - \varepsilon}}`},
	{"ContinuedFraction", `\pi = 3 + \cfrac{1^2}{6 + \cfrac{3^2}{6 + \cfrac{5^2}{6 + \cdots}}}`},

	// --- Big Operators & Limits ---
	{"RiemannSumLimit", `\lim_{n \to \infty} \sum_{k=1}^n f\left(a + k\frac{b-a}{n}\right)\frac{b-a}{n} = \int_a^b f(x)\,dx`},
	{"InfiniteProduct", `\sin(\pi z) = \pi z \prod_{n=1}^\infty \left(1 - \frac{z^2}{n^2}\right)`},
	{"SetUnionsIntersections", `\bigcap_{i=1}^\infty \bigcup_{j=i}^\infty A_j = \limsup_{n \to \infty} A_n`},
	{"SupInfNorm", `\|T\|_{\mathrm{op}} = \sup_{\|x\| \le 1} \|Tx\| = \inf \{ M \ge 0 : \|Tx\| \le M\|x\| \;\forall x \in \mathcal{H} \}`},

	// --- Accents & Vector Calculus ---
	{"AllAccents", `\dot{s} + \ddot{x} + \vec{n} \cdot \hat{u} + \bar{z} + \tilde{\omega} + \overline{A \cup B} + \underline{x_k}`},
	{"MaxwellCurl", `\nabla \times \mathbf{E} = -\frac{\partial \mathbf{B}}{\partial t}, \qquad \nabla \times \mathbf{B} = \mu_0 \mathbf{J} + \mu_0 \varepsilon_0 \frac{\partial \mathbf{E}}{\partial t}`},
	{"NavierStokes", `\rho \left( \frac{\partial \mathbf{u}}{\partial t} + (\mathbf{u} \cdot \nabla)\mathbf{u} \right) = -\nabla p + \mu \nabla^2 \mathbf{u} + \mathbf{f}`},
	{"StokesTheorem", `\int_{\partial \Sigma} \omega = \int_\Sigma d\omega`},

	// --- Stretchy Delimiters ---
	{"InnerProductDirac", `\left\langle \psi \middle| \hat{H} \psi \right\rangle = \int_{-\infty}^{\infty} \overline{\psi(x)} \left( -\frac{\hbar^2}{2m}\frac{d^2}{dx^2} + V(x) \right) \psi(x)\,dx`},
	{"CurlyAndNormDelims", `\left\{ x \in \mathbb{R}^d : \left\| x - x_0 \right\|_2 < \delta \right\}`},
	{"FloorAndCeil", `\left\lfloor \frac{n+1}{2} \right\rfloor + \left\lceil \frac{n-1}{2} \right\rceil = n`},
	{"EvaluatedAtBar", `\left. \frac{d}{dt} f(\gamma(t)) \right|_{t=0} = df_p(\dot{\gamma}(0))`},

	// --- Matrices & Environments ---
	{"DeterminantVMatrix", `\det(A) = \begin{vmatrix} a_{11} & a_{12} & a_{13} \\ a_{21} & a_{22} & a_{23} \\ a_{31} & a_{32} & a_{33} \end{vmatrix}`},
	{"PlainMatrixWithDots", `J = \begin{matrix} \frac{\partial f_1}{\partial x_1} & \cdots & \frac{\partial f_1}{\partial x_n} \\ \vdots & \ddots & \vdots \\ \frac{\partial f_m}{\partial x_1} & \cdots & \frac{\partial f_m}{\partial x_n} \end{matrix}`},
	{"CasesPiecewise", `f(x) = \begin{cases} e^{-1/x^2} & \text{if } x > 0 \\ 0 & \text{if } x \le 0 \end{cases}`},
	{"AlignedDerivation", `\begin{aligned} \|u + v\|^2 &= \langle u + v, u + v \rangle \\ &= \|u\|^2 + 2\Re\langle u, v \rangle + \|v\|^2 \\ &\le (\|u\| + \|v\|)^2 \end{aligned}`},
	{"AlignStarDerivation", `\begin{align*} \mathcal{L}(\theta) &= \mathbb{E}_{x \sim p_{\mathrm{data}}}[\log q_\theta(x)] \\ &\ge \mathrm{ELBO}(\theta, \varphi) \end{align*}`},

	// --- Greek, Blackboard, Calligraphic, Logic, Relations & Spacing ---
	{"GreekShowcaseLower", `\alpha \beta \gamma \delta \epsilon \varepsilon \zeta \eta \theta \vartheta \iota \kappa \lambda \mu \nu \xi \pi \rho \varrho \sigma \tau \upsilon \phi \varphi \chi \psi \omega`},
	{"GreekShowcaseUpper", `\Gamma \Delta \Theta \Lambda \Xi \Pi \Sigma \Upsilon \Phi \Psi \Omega`},
	{"BlackboardAndScript", `\mathbb{N} \subset \mathbb{Z} \subset \mathbb{Q} \subset \mathbb{R} \subset \mathbb{C} \subset \mathbb{H}, \quad \mathcal{F} : \mathcal{L}^2(\mathbb{R}) \to \mathcal{L}^2(\mathbb{R})`},
	{"RelationsAndEquivalences", `a \equiv b \pmod{m}, \quad f \approx g \simeq h \cong k \propto x^2, \quad A \perp B \parallel C`},
	{"ArrowsAndLogic", `\forall \varepsilon > 0 \; \exists \delta > 0 : 0 < |x - a| < \delta \Rightarrow |f(x) - L| < \varepsilon \Leftrightarrow \lim_{x \to a} f(x) = L`},
	{"BinaryOpsAndGeometry", `V \oplus W, \quad A \otimes B, \quad u \circ v \bullet w, \quad \angle ABC = 90^\circ \implies \triangle ABC`},
	{"TrigAndHyperbolic", `\sin^2 x + \cos^2 x = 1, \quad \cosh^2 s - \sinh^2 s = 1, \quad \tanh s = \frac{\sinh s}{\cosh s}`},
	{"LogDetTrace", `\ln \det(\Sigma) = \Tr(\ln \Sigma), \quad \dim \ker(T) + \operatorname{rank}(T) = \dim V`},
	{"PrimesAndTaylor", `f(x) = f(a) + f'(a)(x-a) + \frac{f''(a)}{2!}(x-a)^2 + \frac{f'''(a)}{3!}(x-a)^3 + R_3(x)`},
	{"SpacingShowcase", `a\!b \, c \: d \; e \ f \quad g \qquad h`},
	{"OversetAndSubstack", `\sum_{\substack{1 \le i \le n \\ \gcd(i,n)=1}} i \overset{\text{def}}{=} \frac{n \varphi(n)}{2}`},
	{"UnderbraceLicense", `\underbrace{\text{境内牌照}}_{\text{工信部 / 省通管局}} + \underbrace{x + y}`},
	{"OverbraceCount", `\overbrace{a + a + \cdots + a}^{n \text{ terms}} = \overbrace{na}`},
	{"EinsteinField", `R_{\mu\nu} - \frac{1}{2} R g_{\mu\nu} + \Lambda g_{\mu\nu} = \frac{8\pi G}{c^4} T_{\mu\nu}`},
}

var streamingPrefixes = []string{
	`\frac{1}{2`,
	`\frac{1`,
	`\frac`,
	`\begin{pmatrix} 1 & 2`,
	`\begin{pmatrix} 1 & 2 \\ 3 &`,
	`\begin{aligned} y &= mx +`,
	`\begin{cases} x^2 & x >`,
	`\left( \frac{a + b}{c`,
	`\left\| A - A_n`,
	`\sqrt[3]{x^2 +`,
	`\sqrt[3`,
	`x_{i`,
	`x^{2`,
	`\mathbb{`,
	`\text{unclosed text`,
	`\operatorname*{arg`,
	`\`,
	`{{{x_1^2`,
	`}}} + _i^2`,
	`\unknowncommand{x} + \anotherunknown`,
	`\underbrace`,
	`\underbrace{\text{境内`,
	`\underbrace{x}_`,
	`\overbrace{a + b}^{n`,
}

func TestRealFormulasParseAndLayout(t *testing.T) {
	if len(realFormulas) < 40 {
		t.Fatalf("expected at least 40 real formulas, got %d", len(realFormulas))
	}
	for _, tc := range realFormulas {
		t.Run(tc.name, func(t *testing.T) {
			node, err := Parse(tc.tex)
			if err != nil {
				t.Fatalf("Parse(%q) returned unexpected error: %v", tc.tex, err)
			}
			if node == nil {
				t.Fatalf("Parse(%q) returned nil node", tc.tex)
			}

			for _, disp := range []bool{false, true} {
				box := Layout(tc.tex, Style{
					FontSize: 16,
					Color:    style.RGB(20, 20, 25),
					Display:  disp,
				})
				if box == nil {
					t.Fatalf("Layout(%q, display=%v) returned nil box", tc.tex, disp)
				}
				if !(box.Width > 0) || math.IsNaN(float64(box.Width)) || math.IsInf(float64(box.Width), 0) {
					t.Errorf("invalid Width=%v for %q (display=%v)", box.Width, tc.tex, disp)
				}
				if !(box.TotalHeight() > 0) || box.Height < 0 || box.Depth < 0 {
					t.Errorf("invalid Height=%v Depth=%v for %q (display=%v)", box.Height, box.Depth, tc.tex, disp)
				}
				if len(box.ops) == 0 {
					t.Errorf("expected non-empty draw ops for %q", tc.tex)
				}
			}
		})
	}
}

func TestStreamingAndMalformedPrefixes(t *testing.T) {
	for _, prefix := range streamingPrefixes {
		node, err := Parse(prefix)
		if err != nil {
			t.Errorf("Parse(%q) error: %v", prefix, err)
		}
		if node == nil {
			t.Errorf("Parse(%q) returned nil", prefix)
		}
		box := Layout(prefix, Style{FontSize: 15, Display: true})
		if box == nil || !(box.Width > 0) || !(box.TotalHeight() > 0) {
			t.Errorf("Layout(%q) produced invalid box: %+v", prefix, box)
		}
	}
}

func TestDisplayVsInlineLimitsAndAlphabets(t *testing.T) {
	tex := `\sum_{k=1}^{n} k^2`
	inlineBox := Layout(tex, Style{FontSize: 16, Display: false})
	displayBox := Layout(tex, Style{FontSize: 16, Display: true})

	// In display mode, limits stack above and below \sum so TotalHeight is noticeably larger.
	if displayBox.TotalHeight() <= inlineBox.TotalHeight()*1.15 {
		t.Errorf("expected display sum (%v) to be taller than inline sum (%v)",
			displayBox.TotalHeight(), inlineBox.TotalHeight())
	}

	// Verify \mathbb{R} -> ℝ and \mathcal{L} -> ℒ mapping in parsed AST.
	bbNode, _ := Parse(`\mathbb{R} \times \mathbb{C} \times \mathcal{L}`)
	var glyphs []string
	var walk func(*Node)
	walk = func(n *Node) {
		if n == nil {
			return
		}
		if n.Text != "" {
			glyphs = append(glyphs, n.Text)
		}
		for _, ch := range n.Children {
			walk(ch)
		}
		walk(n.Base)
	}
	walk(bbNode)
	joined := strings.Join(glyphs, " ")
	for _, want := range []string{"ℝ", "ℂ", "ℒ"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected mapped Unicode %q in %q", want, joined)
		}
	}
}

// boxText joins the text that a Box draws.
func boxText(b *Box) string {
	var parts []string
	for _, op := range b.ops {
		if op.kind == opText {
			parts = append(parts, op.text)
		}
	}
	return strings.Join(parts, " ")
}

func TestUnderbraceAndOverbrace(t *testing.T) {
	cases := []struct {
		tex, base, label string
		over             bool
	}{
		{`\underbrace{\text{境内牌照}}_{\text{工信部 / 省通管局}}`, "境内牌照", "工信部 / 省通管局", false},
		{`\overbrace{\text{境内牌照}}^{\text{工信部}}`, "境内牌照", "工信部", true},
		{`\underbrace{\text{base}}`, "base", "", false},
		{`\overbrace{\text{base}}`, "base", "", true},
	}
	for _, tc := range cases {
		for _, disp := range []bool{false, true} {
			box := Layout(tc.tex, Style{FontSize: 16, Display: disp})
			var brace, base, label *drawOp
			for i := range box.ops {
				op := &box.ops[i]
				switch {
				case op.kind == opHBrace:
					brace = op
				case op.kind == opText && op.text == tc.base:
					base = op
				case op.kind == opText && op.text == tc.label:
					label = op
				default:
					t.Errorf("%q: unexpected draw op %+v", tc.tex, *op)
				}
			}
			if brace == nil || base == nil || (label == nil) != (tc.label == "") {
				t.Fatalf("%q display=%v: brace=%v base=%v label=%v", tc.tex, disp, brace, base, label)
			}
			if brace.over != tc.over {
				t.Errorf("%q: over = %v, want %v", tc.tex, brace.over, tc.over)
			}
			if brace.width < base.width {
				t.Errorf("%q: brace width %v is less than base width %v", tc.tex, brace.width, base.width)
			}
			if tc.over && brace.dy+brace.amp >= base.dy || !tc.over && brace.dy <= base.dy {
				t.Errorf("%q: brace at %v is on the wrong side of the base", tc.tex, brace.dy)
			}
			if brace.dy < -box.Height || brace.dy+brace.amp > box.Depth {
				t.Errorf("%q: brace leaves the box %+v", tc.tex, box)
			}
			if label == nil {
				continue
			}
			if tc.over && label.dy >= brace.dy || !tc.over && label.dy <= brace.dy+brace.amp {
				t.Errorf("%q: label baseline %v is not beyond the brace", tc.tex, label.dy)
			}
			braceMid, labelMid := brace.dx+brace.width/2, label.dx+label.width/2
			if math.Abs(float64(braceMid-labelMid)) > 0.01 {
				t.Errorf("%q: label center %v, brace center %v", tc.tex, labelMid, braceMid)
			}
		}
	}

	// No streaming prefix may show the command name.
	for _, full := range []string{cases[0].tex, cases[1].tex} {
		runes := []rune(full)
		for i := 1; i <= len(runes); i++ {
			prefix := string(runes[:i])
			got := boxText(Layout(prefix, Style{FontSize: 16, Display: true}))
			if strings.Contains(got, "underb") || strings.Contains(got, "overb") {
				t.Fatalf("prefix %q draws the command name: %q", prefix, got)
			}
		}
	}
}

func TestCustomMeasureTextCallback(t *testing.T) {
	called := 0
	box := Layout(`x + y`, Style{
		FontSize: 16,
		MeasureText: func(s string, fontSize float32, italic, bold bool) (w, ascent, descent float32) {
			called++
			return float32(len([]rune(s))) * 12, 14, 4
		},
	})
	if called < 3 {
		t.Errorf("expected MeasureText to be invoked for tokens, got %d calls", called)
	}
	if box.Width < 36 {
		t.Errorf("expected box width >= 36 from custom metrics, got %v", box.Width)
	}
}

func TestInlineObjectBoundedLRUCache(t *testing.T) {
	if _, ok := InlineObject("   ", 15, nil); ok {
		t.Errorf("expected whitespace-only TeX to return false")
	}

	dark := false
	colorFn := func() style.Color {
		if dark {
			return style.RGB(240, 240, 245)
		}
		return style.RGB(20, 20, 25)
	}

	obj1, ok := InlineObject(`x_i^2 + \alpha`, 15, colorFn)
	if !ok || obj1.Width <= 0 || obj1.Height <= 0 {
		t.Fatalf("InlineObject failed: ok=%v obj=%+v", ok, obj1)
	}
	dark = true
	obj2, ok := InlineObject(`x_i^2 + \alpha`, 15, colorFn)
	if !ok || obj2.Width != obj1.Width {
		t.Fatalf("InlineObject dark mode mismatch: %+v vs %+v", obj1, obj2)
	}

	// Concurrent stress beyond maxInlineCacheEntries to verify thread-safety & bounded eviction.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 150; i++ {
				tex := `x_{` + string(rune('a'+(i%26))) + `}^` + string(rune('0'+(id%10))) + `+` + strings.Repeat("1", (i%7)+1)
				o, ok := InlineObject(tex, 14+float32(i%3), colorFn)
				if !ok || o.Width <= 0 {
					t.Errorf("concurrent InlineObject failed for %q", tex)
				}
			}
		}(g)
	}
	wg.Wait()

	globalInlineCache.mu.Lock()
	cacheLen := globalInlineCache.order.Len()
	globalInlineCache.mu.Unlock()
	if cacheLen > maxInlineCacheEntries {
		t.Errorf("LRU cache exceeded bound %d: got %d", maxInlineCacheEntries, cacheLen)
	}
}

func TestHeadlessPainterExecutionAndMarkdownIntegration(t *testing.T) {
	var clickedFormula string

	mdOpts := &markdown.Options{
		Extensions: mdparser.Default | mdparser.ExtDollarMath,
		InlineMath: func(tex string, size float32) (markdown.InlineObject, bool) {
			return InlineObject(tex, size, func() style.Color {
				return style.RGB(0, 80, 220)
			})
		},
		Math: func(tex string) {
			BlockElement(tex, 18, style.RGB(180, 20, 40), func(clicked string) {
				clickedFormula = clicked
			})
		},
	}

	doc := strings.Join([]string{
		"Consider Riemannian metric $g_p : T_p M \\times T_p M \\longrightarrow \\mathbb{R}$ and radical $\\sqrt[3]{x^2 + 1}$.",
		"",
		"$$",
		`G = \frac{1}{\cosh^2 s} \begin{pmatrix} 1+k^2 & k \\ k & 1 \end{pmatrix}`,
		"$$",
		"",
		"Streaming prefix check: $\\frac{1}{2 + \\alpha$ and norm $\\|(A - A_n)f\\|_2 \\le \\varepsilon$.",
	}, "\n")

	var blockEl ui.Element
	ct := ui.NewTester(func() {
		ui.Column().Style(
			style.Width(style.Fill),
			style.Background(style.RGB(255, 255, 255)),
			style.Padding(16),
			style.Gap(12),
		).Children(func() {
			markdown.View(doc, mdOpts)
			// Also mount all flagship & streaming formulas directly to exercise every Painter primitive!
			blockEl = BlockElement(
				`\int_\Omega f_r(\omega_i, \omega_o) L_i \cos\theta_i \, d\omega_i = \sqrt{\dot{s}^2 + \tilde{\phi}^2}`,
				18,
				style.RGB(10, 130, 60),
				func(clicked string) {
					clickedFormula = "direct:" + clicked
				},
			)
			for _, f := range realFormulas[:12] {
				BlockElement(f.tex, 15, style.RGB(30, 30, 35), nil)
			}
			for _, pfx := range streamingPrefixes[:6] {
				BlockElement(pfx, 14, style.RGB(60, 60, 70), nil)
			}
		})
	}, 900, 1600)

	ct.Frame()
	img := ct.Image()
	if img == nil {
		t.Fatalf("Tester.Image() returned nil")
	}

	// Verify that both blue inline math pixels and red/green display math pixels were actually painted.
	bluePixels, redPixels, greenPixels := countColoredPixels(img)
	if bluePixels == 0 {
		t.Errorf("expected blue inline math glyphs/lines painted on frame, got 0 pixels")
	}
	if redPixels == 0 {
		t.Errorf("expected red markdown display math block painted on frame, got 0 pixels")
	}
	if greenPixels == 0 {
		t.Errorf("expected green direct BlockElement painted on frame, got 0 pixels")
	}

	// Click the interactive BlockElement and verify onClick fires with the formula TeX.
	r := blockEl.Bounds()
	if r.Empty() {
		t.Fatalf("expected non-empty layout bounds on interactive BlockElement")
	}
	ct.ClickAt(r.Center())
	ct.Frame()
	if !strings.HasPrefix(clickedFormula, "direct:") {
		t.Errorf("expected click callback on BlockElement, got %q", clickedFormula)
	}
}

func countColoredPixels(img *image.RGBA) (blue, red, green int) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := img.RGBAAt(x, y)
			if c.B > 150 && c.R < 80 {
				blue++
			}
			if c.R > 140 && c.G < 80 && c.B < 80 {
				red++
			}
			if c.G > 100 && c.R < 60 && c.B < 90 {
				green++
			}
		}
	}
	return blue, red, green
}

func FuzzLayout(f *testing.F) {
	for _, tc := range realFormulas {
		f.Add(tc.tex)
	}
	for _, pfx := range streamingPrefixes {
		f.Add(pfx)
	}
	f.Add("")
	f.Add(`$$$$`)
	f.Add(`\left( \left[ \left\{ \frac{\sqrt[n]{x_1^2}}{\sum_{k=1}^\infty k} `)
	f.Add(strings.Repeat("{", 100) + "x" + strings.Repeat("}", 50))
	f.Add(`\begin{pmatrix} a & \begin{bmatrix} 1 & 2 \\ 3 & 4 \end{bmatrix} \\ c & d`)

	f.Fuzz(func(t *testing.T, tex string) {
		node, err := Parse(tex)
		if err != nil {
			t.Fatalf("Parse(%q) returned error: %v", tex, err)
		}
		if node == nil {
			t.Fatalf("Parse(%q) returned nil", tex)
		}
		for _, disp := range []bool{false, true} {
			box := LayoutNode(node, Style{FontSize: 16, Display: disp})
			if box == nil {
				t.Fatalf("LayoutNode(%q) returned nil", tex)
			}
			if !(box.Width >= 0) || math.IsNaN(float64(box.Width)) || math.IsInf(float64(box.Width), 0) {
				t.Fatalf("invalid Width=%v for %q", box.Width, tex)
			}
			if !(box.TotalHeight() > 0) || math.IsNaN(float64(box.TotalHeight())) {
				t.Fatalf("invalid TotalHeight=%v for %q", box.TotalHeight(), tex)
			}
		}
	})
}

func TestCorpusPrefixSweepNoPanics(t *testing.T) {
	// Deterministically test every single rune-by-rune streaming prefix of representative complex formulas!
	samples := []string{
		`G = \frac{1}{\cosh^2 s} \begin{pmatrix} 1+k^2 & k \\ k & 1 \end{pmatrix}`,
		`R_s = \left| \frac{n_1 \cos\theta_i - n_2 \cos\theta_t}{n_1 \cos\theta_i + n_2 \cos\theta_t} \right|^2`,
		`f(x) = \begin{cases} \sqrt[3]{x^2 + 1} & \text{if } x \in \mathbb{R} \\ \sum_{k=1}^\infty \binom{n}{k} & \text{otherwise} \end{cases}`,
	}
	for _, full := range samples {
		runes := []rune(full)
		for i := 1; i <= len(runes); i++ {
			prefix := string(runes[:i])
			box := Layout(prefix, Style{FontSize: 15, Display: true})
			if box == nil || !(box.Width > 0) || !(box.TotalHeight() > 0) {
				t.Fatalf("streaming prefix %q produced invalid box: %+v", prefix, box)
			}
		}
	}
}
