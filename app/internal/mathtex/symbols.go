package mathtex

import "strings"

type symbolDef struct {
	Glyph           string
	Class           AtomClass
	BigOp           bool
	Integral        bool
	LimitsInDisplay bool
	Upright         bool
}

var commandSymbols = map[string]symbolDef{
	// Lowercase Greek (italic in math mode).
	"alpha":      {Glyph: "α", Class: AtomOrd},
	"beta":       {Glyph: "β", Class: AtomOrd},
	"gamma":      {Glyph: "γ", Class: AtomOrd},
	"delta":      {Glyph: "δ", Class: AtomOrd},
	"epsilon":    {Glyph: "ϵ", Class: AtomOrd},
	"varepsilon": {Glyph: "ε", Class: AtomOrd},
	"zeta":       {Glyph: "ζ", Class: AtomOrd},
	"eta":        {Glyph: "η", Class: AtomOrd},
	"theta":      {Glyph: "θ", Class: AtomOrd},
	"vartheta":   {Glyph: "ϑ", Class: AtomOrd},
	"iota":       {Glyph: "ι", Class: AtomOrd},
	"kappa":      {Glyph: "κ", Class: AtomOrd},
	"varkappa":   {Glyph: "ϰ", Class: AtomOrd},
	"lambda":     {Glyph: "λ", Class: AtomOrd},
	"mu":         {Glyph: "μ", Class: AtomOrd},
	"nu":         {Glyph: "ν", Class: AtomOrd},
	"xi":         {Glyph: "ξ", Class: AtomOrd},
	"omicron":    {Glyph: "ο", Class: AtomOrd},
	"pi":         {Glyph: "π", Class: AtomOrd},
	"varpi":      {Glyph: "ϖ", Class: AtomOrd},
	"rho":        {Glyph: "ρ", Class: AtomOrd},
	"varrho":     {Glyph: "ϱ", Class: AtomOrd},
	"sigma":      {Glyph: "σ", Class: AtomOrd},
	"varsigma":   {Glyph: "ς", Class: AtomOrd},
	"tau":        {Glyph: "τ", Class: AtomOrd},
	"upsilon":    {Glyph: "υ", Class: AtomOrd},
	"phi":        {Glyph: "ϕ", Class: AtomOrd},
	"varphi":     {Glyph: "φ", Class: AtomOrd},
	"chi":        {Glyph: "χ", Class: AtomOrd},
	"psi":        {Glyph: "ψ", Class: AtomOrd},
	"omega":      {Glyph: "ω", Class: AtomOrd},

	// Uppercase Greek (upright in standard TeX).
	"Gamma":   {Glyph: "Γ", Class: AtomOrd, Upright: true},
	"Delta":   {Glyph: "Δ", Class: AtomOrd, Upright: true},
	"Theta":   {Glyph: "Θ", Class: AtomOrd, Upright: true},
	"Lambda":  {Glyph: "Λ", Class: AtomOrd, Upright: true},
	"Xi":      {Glyph: "Ξ", Class: AtomOrd, Upright: true},
	"Pi":      {Glyph: "Π", Class: AtomOrd, Upright: true},
	"Sigma":   {Glyph: "Σ", Class: AtomOrd, Upright: true},
	"Upsilon": {Glyph: "Υ", Class: AtomOrd, Upright: true},
	"Phi":     {Glyph: "Φ", Class: AtomOrd, Upright: true},
	"Psi":     {Glyph: "Ψ", Class: AtomOrd, Upright: true},
	"Omega":   {Glyph: "Ω", Class: AtomOrd, Upright: true},

	// Large operators with limits above/below in display mode.
	"sum":       {Glyph: "∑", Class: AtomOp, BigOp: true, LimitsInDisplay: true, Upright: true},
	"prod":      {Glyph: "∏", Class: AtomOp, BigOp: true, LimitsInDisplay: true, Upright: true},
	"coprod":    {Glyph: "∐", Class: AtomOp, BigOp: true, LimitsInDisplay: true, Upright: true},
	"bigcup":    {Glyph: "⋃", Class: AtomOp, BigOp: true, LimitsInDisplay: true, Upright: true},
	"bigcap":    {Glyph: "⋂", Class: AtomOp, BigOp: true, LimitsInDisplay: true, Upright: true},
	"bigoplus":  {Glyph: "⨁", Class: AtomOp, BigOp: true, LimitsInDisplay: true, Upright: true},
	"bigotimes": {Glyph: "⨂", Class: AtomOp, BigOp: true, LimitsInDisplay: true, Upright: true},
	"bigodot":   {Glyph: "⨀", Class: AtomOp, BigOp: true, LimitsInDisplay: true, Upright: true},
	"biguplus":  {Glyph: "⨄", Class: AtomOp, BigOp: true, LimitsInDisplay: true, Upright: true},
	"bigsqcup":  {Glyph: "⨆", Class: AtomOp, BigOp: true, LimitsInDisplay: true, Upright: true},
	"bigvee":    {Glyph: "⋁", Class: AtomOp, BigOp: true, LimitsInDisplay: true, Upright: true},
	"bigwedge":  {Glyph: "⋀", Class: AtomOp, BigOp: true, LimitsInDisplay: true, Upright: true},

	// Integrals (side limits by default unless \limits is given).
	"int":   {Glyph: "∫", Class: AtomOp, BigOp: true, Integral: true, Upright: true},
	"iint":  {Glyph: "∬", Class: AtomOp, BigOp: true, Integral: true, Upright: true},
	"iiint": {Glyph: "∭", Class: AtomOp, BigOp: true, Integral: true, Upright: true},
	"oint":  {Glyph: "∮", Class: AtomOp, BigOp: true, Integral: true, Upright: true},

	// Named upright math operators.
	"sin":    {Glyph: "sin", Class: AtomOp, Upright: true},
	"cos":    {Glyph: "cos", Class: AtomOp, Upright: true},
	"tan":    {Glyph: "tan", Class: AtomOp, Upright: true},
	"cot":    {Glyph: "cot", Class: AtomOp, Upright: true},
	"sec":    {Glyph: "sec", Class: AtomOp, Upright: true},
	"csc":    {Glyph: "csc", Class: AtomOp, Upright: true},
	"arcsin": {Glyph: "arcsin", Class: AtomOp, Upright: true},
	"arccos": {Glyph: "arccos", Class: AtomOp, Upright: true},
	"arctan": {Glyph: "arctan", Class: AtomOp, Upright: true},
	"sinh":   {Glyph: "sinh", Class: AtomOp, Upright: true},
	"cosh":   {Glyph: "cosh", Class: AtomOp, Upright: true},
	"tanh":   {Glyph: "tanh", Class: AtomOp, Upright: true},
	"coth":   {Glyph: "coth", Class: AtomOp, Upright: true},
	"ln":     {Glyph: "ln", Class: AtomOp, Upright: true},
	"log":    {Glyph: "log", Class: AtomOp, Upright: true},
	"lg":     {Glyph: "lg", Class: AtomOp, Upright: true},
	"exp":    {Glyph: "exp", Class: AtomOp, Upright: true},
	"dim":    {Glyph: "dim", Class: AtomOp, Upright: true},
	"ker":    {Glyph: "ker", Class: AtomOp, Upright: true},
	"hom":    {Glyph: "hom", Class: AtomOp, Upright: true},
	"deg":    {Glyph: "deg", Class: AtomOp, Upright: true},
	"arg":    {Glyph: "arg", Class: AtomOp, Upright: true},
	"Tr":     {Glyph: "Tr", Class: AtomOp, Upright: true},
	"tr":     {Glyph: "tr", Class: AtomOp, Upright: true},
	"rank":   {Glyph: "rank", Class: AtomOp, Upright: true},
	"diag":   {Glyph: "diag", Class: AtomOp, Upright: true},
	"sgn":    {Glyph: "sgn", Class: AtomOp, Upright: true},
	"erf":    {Glyph: "erf", Class: AtomOp, Upright: true},
	"bmod":   {Glyph: "mod", Class: AtomBin, Upright: true},
	"mod":    {Glyph: "mod", Class: AtomOp, Upright: true},

	// Named upright operators that take limits in display mode.
	"lim":    {Glyph: "lim", Class: AtomOp, LimitsInDisplay: true, Upright: true},
	"limsup": {Glyph: "lim sup", Class: AtomOp, LimitsInDisplay: true, Upright: true},
	"liminf": {Glyph: "lim inf", Class: AtomOp, LimitsInDisplay: true, Upright: true},
	"min":    {Glyph: "min", Class: AtomOp, LimitsInDisplay: true, Upright: true},
	"max":    {Glyph: "max", Class: AtomOp, LimitsInDisplay: true, Upright: true},
	"sup":    {Glyph: "sup", Class: AtomOp, LimitsInDisplay: true, Upright: true},
	"inf":    {Glyph: "inf", Class: AtomOp, LimitsInDisplay: true, Upright: true},
	"det":    {Glyph: "det", Class: AtomOp, LimitsInDisplay: true, Upright: true},
	"gcd":    {Glyph: "gcd", Class: AtomOp, LimitsInDisplay: true, Upright: true},
	"Pr":     {Glyph: "Pr", Class: AtomOp, LimitsInDisplay: true, Upright: true},
	"argmax": {Glyph: "arg max", Class: AtomOp, LimitsInDisplay: true, Upright: true},
	"argmin": {Glyph: "arg min", Class: AtomOp, LimitsInDisplay: true, Upright: true},

	// Calculus, physics, logic, set theory, and miscellaneous STEM ordinaries.
	"partial":    {Glyph: "∂", Class: AtomOrd, Upright: true},
	"nabla":      {Glyph: "∇", Class: AtomOrd, Upright: true},
	"infty":      {Glyph: "∞", Class: AtomOrd, Upright: true},
	"forall":     {Glyph: "∀", Class: AtomOrd, Upright: true},
	"exists":     {Glyph: "∃", Class: AtomOrd, Upright: true},
	"nexists":    {Glyph: "∄", Class: AtomOrd, Upright: true},
	"neg":        {Glyph: "¬", Class: AtomOrd, Upright: true},
	"lnot":       {Glyph: "¬", Class: AtomOrd, Upright: true},
	"emptyset":   {Glyph: "∅", Class: AtomOrd, Upright: true},
	"varnothing": {Glyph: "∅", Class: AtomOrd, Upright: true},
	"hbar":       {Glyph: "ℏ", Class: AtomOrd},
	"ell":        {Glyph: "ℓ", Class: AtomOrd},
	"Re":         {Glyph: "ℜ", Class: AtomOrd, Upright: true},
	"Im":         {Glyph: "ℑ", Class: AtomOrd, Upright: true},
	"wp":         {Glyph: "℘", Class: AtomOrd},
	"aleph":      {Glyph: "ℵ", Class: AtomOrd, Upright: true},
	"angle":      {Glyph: "∠", Class: AtomOrd, Upright: true},
	"triangle":   {Glyph: "△", Class: AtomOrd, Upright: true},
	"top":        {Glyph: "⊤", Class: AtomOrd, Upright: true},
	"bot":        {Glyph: "⊥", Class: AtomOrd, Upright: true},
	"prime":      {Glyph: "′", Class: AtomOrd, Upright: true},
	"degree":     {Glyph: "°", Class: AtomOrd, Upright: true},
	"backslash":  {Glyph: `\`, Class: AtomOrd, Upright: true},
	"dots":       {Glyph: "…", Class: AtomOrd, Upright: true},
	"ldots":      {Glyph: "…", Class: AtomOrd, Upright: true},
	"cdots":      {Glyph: "⋯", Class: AtomOrd, Upright: true},
	"vdots":      {Glyph: "⋮", Class: AtomOrd, Upright: true},
	"ddots":      {Glyph: "⋱", Class: AtomOrd, Upright: true},

	// Escaped punctuation and delimiters.
	"{":      {Glyph: "{", Class: AtomOpen, Upright: true},
	"}":      {Glyph: "}", Class: AtomClose, Upright: true},
	"lbrace": {Glyph: "{", Class: AtomOpen, Upright: true},
	"rbrace": {Glyph: "}", Class: AtomClose, Upright: true},
	"|":      {Glyph: "‖", Class: AtomOrd, Upright: true},
	"Vert":   {Glyph: "‖", Class: AtomOrd, Upright: true},
	"vert":   {Glyph: "|", Class: AtomOrd, Upright: true},
	"langle": {Glyph: "⟨", Class: AtomOpen, Upright: true},
	"rangle": {Glyph: "⟩", Class: AtomClose, Upright: true},
	"lfloor": {Glyph: "⌊", Class: AtomOpen, Upright: true},
	"rfloor": {Glyph: "⌋", Class: AtomClose, Upright: true},
	"lceil":  {Glyph: "⌈", Class: AtomOpen, Upright: true},
	"rceil":  {Glyph: "⌉", Class: AtomClose, Upright: true},
	"%":      {Glyph: "%", Class: AtomOrd, Upright: true},
	"$":      {Glyph: "$", Class: AtomOrd, Upright: true},
	"&":      {Glyph: "&", Class: AtomOrd, Upright: true},
	"#":      {Glyph: "#", Class: AtomOrd, Upright: true},
	"_":      {Glyph: "_", Class: AtomOrd, Upright: true},

	// Binary operators.
	"pm":              {Glyph: "±", Class: AtomBin, Upright: true},
	"mp":              {Glyph: "∓", Class: AtomBin, Upright: true},
	"times":           {Glyph: "×", Class: AtomBin, Upright: true},
	"div":             {Glyph: "÷", Class: AtomBin, Upright: true},
	"cdot":            {Glyph: "⋅", Class: AtomBin, Upright: true},
	"cdotp":           {Glyph: "⋅", Class: AtomBin, Upright: true},
	"ast":             {Glyph: "∗", Class: AtomBin, Upright: true},
	"star":            {Glyph: "⋆", Class: AtomBin, Upright: true},
	"circ":            {Glyph: "∘", Class: AtomBin, Upright: true},
	"bullet":          {Glyph: "∙", Class: AtomBin, Upright: true},
	"oplus":           {Glyph: "⊕", Class: AtomBin, Upright: true},
	"ominus":          {Glyph: "⊖", Class: AtomBin, Upright: true},
	"otimes":          {Glyph: "⊗", Class: AtomBin, Upright: true},
	"oslash":          {Glyph: "⊘", Class: AtomBin, Upright: true},
	"odot":            {Glyph: "⊙", Class: AtomBin, Upright: true},
	"cup":             {Glyph: "∪", Class: AtomBin, Upright: true},
	"cap":             {Glyph: "∩", Class: AtomBin, Upright: true},
	"setminus":        {Glyph: "∖", Class: AtomBin, Upright: true},
	"wedge":           {Glyph: "∧", Class: AtomBin, Upright: true},
	"land":            {Glyph: "∧", Class: AtomBin, Upright: true},
	"vee":             {Glyph: "∨", Class: AtomBin, Upright: true},
	"lor":             {Glyph: "∨", Class: AtomBin, Upright: true},
	"dagger":          {Glyph: "†", Class: AtomBin, Upright: true},
	"ddagger":         {Glyph: "‡", Class: AtomBin, Upright: true},
	"bigtriangleup":   {Glyph: "△", Class: AtomBin, Upright: true},
	"bigtriangledown": {Glyph: "▽", Class: AtomBin, Upright: true},

	// Relations & Arrows.
	"in":                 {Glyph: "∈", Class: AtomRel, Upright: true},
	"notin":              {Glyph: "∉", Class: AtomRel, Upright: true},
	"ni":                 {Glyph: "∋", Class: AtomRel, Upright: true},
	"subset":             {Glyph: "⊂", Class: AtomRel, Upright: true},
	"supset":             {Glyph: "⊃", Class: AtomRel, Upright: true},
	"subseteq":           {Glyph: "⊆", Class: AtomRel, Upright: true},
	"supseteq":           {Glyph: "⊇", Class: AtomRel, Upright: true},
	"subsetneq":          {Glyph: "⊊", Class: AtomRel, Upright: true},
	"supsetneq":          {Glyph: "⊋", Class: AtomRel, Upright: true},
	"le":                 {Glyph: "≤", Class: AtomRel, Upright: true},
	"leq":                {Glyph: "≤", Class: AtomRel, Upright: true},
	"ge":                 {Glyph: "≥", Class: AtomRel, Upright: true},
	"geq":                {Glyph: "≥", Class: AtomRel, Upright: true},
	"ll":                 {Glyph: "≪", Class: AtomRel, Upright: true},
	"gg":                 {Glyph: "≫", Class: AtomRel, Upright: true},
	"neq":                {Glyph: "≠", Class: AtomRel, Upright: true},
	"ne":                 {Glyph: "≠", Class: AtomRel, Upright: true},
	"approx":             {Glyph: "≈", Class: AtomRel, Upright: true},
	"equiv":              {Glyph: "≡", Class: AtomRel, Upright: true},
	"sim":                {Glyph: "∼", Class: AtomRel, Upright: true},
	"simeq":              {Glyph: "≃", Class: AtomRel, Upright: true},
	"cong":               {Glyph: "≅", Class: AtomRel, Upright: true},
	"propto":             {Glyph: "∝", Class: AtomRel, Upright: true},
	"perp":               {Glyph: "⊥", Class: AtomRel, Upright: true},
	"parallel":           {Glyph: "∥", Class: AtomRel, Upright: true},
	"mid":                {Glyph: "∣", Class: AtomRel, Upright: true},
	"nmid":               {Glyph: "∤", Class: AtomRel, Upright: true},
	"vdash":              {Glyph: "⊢", Class: AtomRel, Upright: true},
	"models":             {Glyph: "⊨", Class: AtomRel, Upright: true},
	"prec":               {Glyph: "≺", Class: AtomRel, Upright: true},
	"succ":               {Glyph: "≻", Class: AtomRel, Upright: true},
	"preceq":             {Glyph: "⪯", Class: AtomRel, Upright: true},
	"succeq":             {Glyph: "⪰", Class: AtomRel, Upright: true},
	"triangleq":          {Glyph: "≜", Class: AtomRel, Upright: true},
	"doteq":              {Glyph: "≐", Class: AtomRel, Upright: true},
	"colon":              {Glyph: ":", Class: AtomPunct, Upright: true},
	"to":                 {Glyph: "→", Class: AtomRel, Upright: true},
	"rightarrow":         {Glyph: "→", Class: AtomRel, Upright: true},
	"leftarrow":          {Glyph: "←", Class: AtomRel, Upright: true},
	"gets":               {Glyph: "←", Class: AtomRel, Upright: true},
	"leftrightarrow":     {Glyph: "↔", Class: AtomRel, Upright: true},
	"longrightarrow":     {Glyph: "⟶", Class: AtomRel, Upright: true},
	"longleftarrow":      {Glyph: "⟵", Class: AtomRel, Upright: true},
	"longleftrightarrow": {Glyph: "⟷", Class: AtomRel, Upright: true},
	"mapsto":             {Glyph: "↦", Class: AtomRel, Upright: true},
	"longmapsto":         {Glyph: "⟼", Class: AtomRel, Upright: true},
	"Rightarrow":         {Glyph: "⇒", Class: AtomRel, Upright: true},
	"Leftarrow":          {Glyph: "⇐", Class: AtomRel, Upright: true},
	"Leftrightarrow":     {Glyph: "⇔", Class: AtomRel, Upright: true},
	"Longrightarrow":     {Glyph: "⟹", Class: AtomRel, Upright: true},
	"Longleftarrow":      {Glyph: "⟸", Class: AtomRel, Upright: true},
	"Longleftrightarrow": {Glyph: "⟺", Class: AtomRel, Upright: true},
	"implies":            {Glyph: "⟹", Class: AtomRel, Upright: true},
	"iff":                {Glyph: "⟺", Class: AtomRel, Upright: true},
	"uparrow":            {Glyph: "↑", Class: AtomRel, Upright: true},
	"downarrow":          {Glyph: "↓", Class: AtomRel, Upright: true},
	"updownarrow":        {Glyph: "↕", Class: AtomRel, Upright: true},
	"nearrow":            {Glyph: "↗", Class: AtomRel, Upright: true},
	"searrow":            {Glyph: "↘", Class: AtomRel, Upright: true},
	"hookrightarrow":     {Glyph: "↪", Class: AtomRel, Upright: true},
	"hookleftarrow":      {Glyph: "↩", Class: AtomRel, Upright: true},
}

var spaceCommands = map[string]float32{
	",":            3.0 / 18.0,
	"thinspace":    3.0 / 18.0,
	":":            4.0 / 18.0,
	">":            4.0 / 18.0,
	"medspace":     4.0 / 18.0,
	";":            5.0 / 18.0,
	"thickspace":   5.0 / 18.0,
	"!":            -3.0 / 18.0,
	"negthinspace": -3.0 / 18.0,
	" ":            0.33,
	"quad":         1.0,
	"qquad":        2.0,
	"enspace":      0.5,
}

var accentCommands = map[string]AccentKind{
	"dot":            AccentDot,
	"ddot":           AccentDDot,
	"vec":            AccentVec,
	"overrightarrow": AccentVec,
	"hat":            AccentHat,
	"widehat":        AccentWideHat,
	"bar":            AccentBar,
	"overline":       AccentOverline,
	"underline":      AccentUnderline,
	"tilde":          AccentTilde,
	"widetilde":      AccentWideTilde,
}

var fontCommands = map[string]FontVariant{
	"mathrm":     FontRoman,
	"rm":         FontRoman,
	"mathit":     FontItalic,
	"mathbf":     FontBold,
	"boldsymbol": FontBold,
	"bm":         FontBold,
	"mathbb":     FontBlackboard,
	"Bbb":        FontBlackboard,
	"mathcal":    FontCal,
	"cal":        FontCal,
	"mathscr":    FontCal,
	"mathfrak":   FontFraktur,
	"mathtt":     FontMono,
	"text":       FontText,
	"textrm":     FontText,
	"mbox":       FontText,
	"hbox":       FontText,
	"textbf":     FontTextBold,
	"textit":     FontTextItalic,
	"texttt":     FontMono,
}

func lookupCommand(cmd string) (symbolDef, bool) {
	d, ok := commandSymbols[cmd]
	return d, ok
}

func lookupSpace(cmd string) (float32, bool) {
	w, ok := spaceCommands[cmd]
	return w, ok
}

func lookupAccent(cmd string) (AccentKind, bool) {
	a, ok := accentCommands[cmd]
	return a, ok
}

// lookupBrace reports whether cmd draws a horizontal brace, and on which side.
func lookupBrace(cmd string) (over, ok bool) {
	switch cmd {
	case "overbrace":
		return true, true
	case "underbrace":
		return false, true
	default:
		return false, false
	}
}

// isPartialBraceCommand reports whether cmd is the start of a brace command
// that is still streaming in, such as "underbra".
func isPartialBraceCommand(cmd string) bool {
	return len(cmd) >= 5 && (strings.HasPrefix("underbrace", cmd) || strings.HasPrefix("overbrace", cmd))
}

func lookupFontCommand(cmd string) (FontVariant, bool) {
	f, ok := fontCommands[cmd]
	return f, ok
}

// lookupBigSize maps manual delimiter sizing macros (\big, \Bigl, \biggr, \Bigg, ...).
func lookupBigSize(cmd string) (scale float32, class AtomClass, ok bool) {
	switch cmd {
	case "big":
		return 1.25, AtomOrd, true
	case "bigl":
		return 1.25, AtomOpen, true
	case "bigr":
		return 1.25, AtomClose, true
	case "bigm":
		return 1.25, AtomRel, true
	case "Big":
		return 1.6, AtomOrd, true
	case "Bigl":
		return 1.6, AtomOpen, true
	case "Bigr":
		return 1.6, AtomClose, true
	case "Bigm":
		return 1.6, AtomRel, true
	case "bigg":
		return 2.0, AtomOrd, true
	case "biggl":
		return 2.0, AtomOpen, true
	case "biggr":
		return 2.0, AtomClose, true
	case "biggm":
		return 2.0, AtomRel, true
	case "Bigg":
		return 2.4, AtomOrd, true
	case "Biggl":
		return 2.4, AtomOpen, true
	case "Biggr":
		return 2.4, AtomClose, true
	case "Biggm":
		return 2.4, AtomRel, true
	default:
		return 0, AtomOrd, false
	}
}

// normalizeDelimiter canonicalizes delimiter tokens used with \left, \right, or \big.
func normalizeDelimiter(tok string) string {
	switch tok {
	case "(", ")", "[", "]", "|", "/", ".":
		return tok
	case "{", `\{`, `\lbrace`:
		return "{"
	case "}", `\}`, `\rbrace`:
		return "}"
	case `\vert`, `\mid`:
		return "|"
	case `\|`, `\Vert`, `\parallel`, "‖":
		return "‖"
	case `\langle`, "⟨", "<":
		return "⟨"
	case `\rangle`, "⟩", ">":
		return "⟩"
	case `\lfloor`, "⌊":
		return "⌊"
	case `\rfloor`, "⌋":
		return "⌋"
	case `\lceil`, "⌈":
		return "⌈"
	case `\rceil`, "⌉":
		return "⌉"
	case `\backslash`:
		return `\`
	default:
		return tok
	}
}

func classifyRune(r rune) (glyph string, class AtomClass, upright bool) {
	switch r {
	case '+':
		return "+", AtomBin, true
	case '-', '−':
		return "−", AtomBin, true
	case '*':
		return "∗", AtomBin, true
	case '=', '<', '>':
		return string(r), AtomRel, true
	case ':':
		return ":", AtomRel, true
	case ',', ';':
		return string(r), AtomPunct, true
	case '(', '[', '⟨', '⌊', '⌈':
		return string(r), AtomOpen, true
	case ')', ']', '!', '?', '⟩', '⌋', '⌉':
		return string(r), AtomClose, true
	case '|':
		return "|", AtomOrd, true
	case '/', '.', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9', '°', '%':
		return string(r), AtomOrd, true
	default:
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return string(r), AtomOrd, false
		}
		if r >= 'α' && r <= 'ω' {
			return string(r), AtomOrd, false
		}
		return string(r), AtomOrd, true
	}
}

// applyMathAlphabet converts ASCII letters/digits into Unicode mathematical
// double-struck (\mathbb), calligraphic/script (\mathcal), or Fraktur (\mathfrak)
// code points, respecting BMP Letterlike Symbols exceptions so system fonts render cleanly.
func applyMathAlphabet(s string, variant FontVariant) string {
	switch variant {
	case FontBlackboard:
		var b strings.Builder
		for _, r := range s {
			b.WriteRune(toBlackboard(r))
		}
		return b.String()
	case FontCal:
		var b strings.Builder
		for _, r := range s {
			b.WriteRune(toCalligraphic(r))
		}
		return b.String()
	case FontFraktur:
		var b strings.Builder
		for _, r := range s {
			b.WriteRune(toFraktur(r))
		}
		return b.String()
	default:
		return s
	}
}

func toBlackboard(r rune) rune {
	switch r {
	case 'C':
		return 'ℂ'
	case 'H':
		return 'ℍ'
	case 'N':
		return 'ℕ'
	case 'P':
		return 'ℙ'
	case 'Q':
		return 'ℚ'
	case 'R':
		return 'ℝ'
	case 'Z':
		return 'ℤ'
	}
	if r >= 'A' && r <= 'Z' {
		return 0x1D538 + (r - 'A')
	}
	if r >= 'a' && r <= 'z' {
		return 0x1D552 + (r - 'a')
	}
	if r >= '0' && r <= '9' {
		return 0x1D7D8 + (r - '0')
	}
	return r
}

func toCalligraphic(r rune) rune {
	switch r {
	case 'B':
		return 'ℬ'
	case 'E':
		return 'ℰ'
	case 'F':
		return 'ℱ'
	case 'H':
		return 'ℋ'
	case 'I':
		return 'ℐ'
	case 'L':
		return 'ℒ'
	case 'M':
		return 'ℳ'
	case 'R':
		return 'ℛ'
	case 'e':
		return 'ℯ'
	case 'g':
		return 'ℊ'
	case 'o':
		return 'ℴ'
	}
	if r >= 'A' && r <= 'Z' {
		return 0x1D49C + (r - 'A')
	}
	if r >= 'a' && r <= 'z' {
		return 0x1D4B6 + (r - 'a')
	}
	return r
}

func toFraktur(r rune) rune {
	switch r {
	case 'C':
		return 'ℭ'
	case 'H':
		return 'ℌ'
	case 'I':
		return 'ℑ'
	case 'R':
		return 'ℜ'
	case 'Z':
		return 'ℤ'
	}
	if r >= 'A' && r <= 'Z' {
		return 0x1D504 + (r - 'A')
	}
	if r >= 'a' && r <= 'z' {
		return 0x1D51E + (r - 'a')
	}
	return r
}
