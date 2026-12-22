package sheetscore

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func assertAlmostEqual(t *testing.T, label string, got any, want float64, tol float64) {
	t.Helper()
	f, ok := asFloat(got)
	if !ok {
		t.Fatalf("%s: expected float ~%v, got non-numeric %#v", label, want, got)
	}
	if math.Abs(f-want) > tol {
		t.Fatalf("%s: got %v, want %v (tol %v)", label, f, want, tol)
	}
}

func TestScaffoldCheckAndXLSXRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := Scaffold(dir, "2026 预算与经营模型"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	if !IsSheetsFolder(dir) {
		t.Fatalf("expected IsSheetsFolder(%s) == true", dir)
	}
	if got := ReadTitle(dir); got != "2026 预算与经营模型" {
		t.Fatalf("ReadTitle = %q, want %q", got, "2026 预算与经营模型")
	}

	findings := Check(dir)
	for _, f := range findings {
		if f.Level == "error" {
			t.Fatalf("unexpected Check error on scaffolded folder: %+v", f)
		}
	}

	// Verify workbook.xlsx is a valid OOXML ZIP with xl/workbook.xml & xl/worksheets/sheet1.xml
	xlsxBytes, err := os.ReadFile(filepath.Join(dir, WorkbookRelPath))
	if err != nil {
		t.Fatalf("read workbook.xlsx: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(xlsxBytes), int64(len(xlsxBytes)))
	if err != nil {
		t.Fatalf("open workbook.xlsx zip: %v", err)
	}
	parts := map[string]bool{}
	for _, f := range zr.File {
		parts[f.Name] = true
	}
	for _, reqPart := range []string{"[Content_Types].xml", "_rels/.rels", "xl/workbook.xml", "xl/styles.xml", "xl/sharedStrings.xml", "xl/worksheets/sheet1.xml"} {
		if !parts[reqPart] {
			t.Fatalf("workbook.xlsx missing required OOXML part %q", reqPart)
		}
	}

	// Build multi-sheet workbook with styles, col widths, freeze panes, formulas, booleans, XML special chars
	host, err := NewHost(dir)
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	defer host.Close()

	_, err = host.AgentUpdate(map[string]any{
		"kind": "applyEdits",
		"base": 0, // verify base:0 compatibility on fresh revision 1 workbook
		"edits": []any{
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Sheet1",
				"topLeft": "A1",
				"rows": [][]any{
					{"科目 <RMB>", "Q1", "Q2", "合计", "达标"},
					{"云订阅 & AI", 125000.5, 174999.5, "=SUM(B2:C2)", "=D2>=300000"},
					{"算力成本", 45000, 55000, "=B3+C3", false},
					{"毛利率", "=(B2-B3)/B2", "=(C2-C3)/C2", "=(D2-D3)/D2", "  保留首尾空格  "},
				},
			},
			map[string]any{
				"kind":   "formatCells",
				"sheet":  "Sheet1",
				"ranges": []string{"A1:E1"},
				"format": map[string]any{
					"bold":      true,
					"italic":    true,
					"fillColor": map[string]any{"kind": "rgb", "hex": "#edf2ee"},
					"font":      map[string]any{"size": 12, "color": "#335cbd"},
					"align":     "center",
				},
			},
			map[string]any{
				"kind":   "formatCells",
				"sheet":  "Sheet1",
				"range":  "B2:D3",
				"numFmt": "¥#,##0.00",
			},
			map[string]any{
				"kind":   "formatCells",
				"sheet":  "Sheet1",
				"range":  "B4:D4",
				"format": map[string]any{"numberFormat": map[string]any{"pattern": "0.00%"}},
			},
			map[string]any{"kind": "setColWidth", "sheet": "Sheet1", "col": "A", "px": 168},
			map[string]any{"kind": "setFreeze", "sheet": "Sheet1", "rows": 1, "cols": 1},
			map[string]any{"kind": "addSheet", "name": "Q1 Data"},
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Q1 Data",
				"topLeft": "A1",
				"rows": [][]any{
					{"来自主表合计", "=Sheet1!D2"},
				},
			},
			map[string]any{
				"kind":  "addChart",
				"id":    "chart_rev",
				"sheet": "Sheet1",
				"type":  "bar",
				"title": "营收与成本对比",
				"range": "Sheet1!A1:C3",
			},
		},
	})
	if err != nil {
		t.Fatalf("AgentUpdate: %v", err)
	}

	// Re-open from disk to test full OOXML .xlsx + sheet.json round-trip
	host2, err := NewHost(dir)
	if err != nil {
		t.Fatalf("NewHost reopen: %v", err)
	}
	defer host2.Close()

	readRes, err := host2.AgentRead(map[string]any{"kind": "readCells", "sheet": "Sheet1", "range": "A1:E4"}, nil)
	if err != nil {
		t.Fatalf("AgentRead(Sheet1): %v", err)
	}
	cellsMap := readRes["cells"].(map[string]any)
	d2 := cellsMap["D2"].(map[string]any)
	assertAlmostEqual(t, "D2 SUM", d2["v"], 300000.0, 1e-6)
	if d2["f"] != "=SUM(B2:C2)" {
		t.Fatalf("D2 formula = %v, want =SUM(B2:C2)", d2["f"])
	}
	if d2["w"] != "¥300,000.00" {
		t.Fatalf("D2 formatted display = %v, want ¥300,000.00", d2["w"])
	}
	e2 := cellsMap["E2"].(map[string]any)
	if e2["v"] != true {
		t.Fatalf("E2 bool = %v, want true", e2["v"])
	}
	e4 := cellsMap["E4"].(map[string]any)
	if e4["v"] != "  保留首尾空格  " {
		t.Fatalf("E4 preserved spaces = %q", e4["v"])
	}
	a1 := cellsMap["A1"].(map[string]any)
	if a1["v"] != "科目 <RMB>" {
		t.Fatalf("A1 XML escaped string = %q", a1["v"])
	}
	stA1 := a1["s"].(CellStyle)
	if !stA1.Bold || !stA1.Italic || stA1.FillColor != "#edf2ee" || stA1.FontColor != "#335cbd" || stA1.Align != "center" {
		t.Fatalf("A1 style round-trip mismatch: %+v", stA1)
	}

	snap := host2.StateSnapshot()
	sheetsSnap := snap["sheets"].([]map[string]any)
	if sheetsSnap[0]["frozenRows"] != 1 || sheetsSnap[0]["frozenCols"] != 1 {
		t.Fatalf("expected frozenRows=1 frozenCols=1, got %+v", sheetsSnap[0])
	}
	cwMap := sheetsSnap[0]["colWidths"].(map[string]float64)
	if math.Abs(cwMap["0"]-168) > 2 {
		t.Fatalf("expected col A width ~168px after round-trip, got %v", cwMap["0"])
	}
	charts := snap["charts"].([]ChartSpec)
	if len(charts) != 1 || charts[0].ID != "chart_rev" {
		t.Fatalf("expected chart_rev persisted in sheet.json, got %+v", charts)
	}

	q1Read, err := host2.AgentRead(map[string]any{"sheet": "Q1 Data", "range": "A1:B1"}, nil)
	if err != nil {
		t.Fatalf("AgentRead(Q1 Data): %v", err)
	}
	b1Cell := q1Read["cells"].(map[string]any)["B1"].(map[string]any)
	assertAlmostEqual(t, "Q1 Data!B1 cross-sheet", b1Cell["v"], 300000.0, 1e-6)

	// Corrupt workbook.xlsx -> Check must report an error
	corruptDir := t.TempDir()
	if err := Scaffold(corruptDir, "Corrupt"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, WorkbookRelPath), []byte("not-a-zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	cFindings := Check(corruptDir)
	hasErr := false
	for _, f := range cFindings {
		if f.File == WorkbookRelPath && f.Level == "error" {
			hasErr = true
		}
	}
	if !hasErr {
		t.Fatalf("expected Check error on corrupt workbook.xlsx, got %+v", cFindings)
	}
}

func TestFormulaEngine70PlusFunctionsAndCycleDetection(t *testing.T) {
	dir := t.TempDir()
	if err := Scaffold(dir, "Formula Matrix"); err != nil {
		t.Fatal(err)
	}
	h, err := NewHost(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	// Populate lookup & dataset tab `'Q1 Data'`
	_, err = h.AgentUpdate(map[string]any{
		"edits": []any{
			map[string]any{"kind": "addSheet", "name": "Q1 Data"},
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Q1 Data",
				"topLeft": "A1",
				"rows": [][]any{
					{"SKU", "Region", "Category", "Units", "Price", "Revenue"},
					{"S101", "APAC", "Cloud Pro", 10, 120, "=D2*E2"},
					{"S102", "EMEA", "Cloud Enterprise", 20, 250, "=D3*E3"},
					{"S103", "APAC", "Cloud Enterprise", 30, 200, "=D4*E4"},
					{"S104", "AMER", "OnPrem Core", 15, 100, "=D5*E5"},
					{"S105", "APAC", "OnPrem Plus", "", 180, 0},
				},
			},
			// Cash flows on Sheet1 row 1 for NPV & IRR: CF0=-1000, CF1=400, CF2=500, CF3=600
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Sheet1",
				"topLeft": "A1",
				"rows": [][]any{
					{-1000, 400, 500, 600},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("setup dataset: %v", err)
	}

	type formulaCase struct {
		name    string
		formula string
		wantNum *float64
		wantStr *string
		wantB   *bool
		tol     float64
	}
	num := func(v float64) *float64 { return &v }
	str := func(v string) *string { return &v }
	bl := func(v bool) *bool { return &v }

	cases := []formulaCase{
		// 1. Aggregates & Statistics
		{name: "SUM cross-sheet", formula: `=SUM('Q1 Data'!F2:F5)`, wantNum: num(13700)},
		{name: "AVERAGE", formula: `=AVERAGE('Q1 Data'!D2:D5)`, wantNum: num(18.75)},
		{name: "MEDIAN even", formula: `=MEDIAN('Q1 Data'!D2:D5)`, wantNum: num(17.5)},
		{name: "COUNT numeric", formula: `=COUNT('Q1 Data'!D2:D6)`, wantNum: num(4)},
		{name: "COUNTA non-empty", formula: `=COUNTA('Q1 Data'!A2:A6)`, wantNum: num(5)},
		{name: "COUNTBLANK", formula: `=COUNTBLANK('Q1 Data'!D2:D6)`, wantNum: num(1)},
		{name: "MIN", formula: `=MIN('Q1 Data'!F2:F5)`, wantNum: num(1200)},
		{name: "MAX", formula: `=MAX('Q1 Data'!F2:F5)`, wantNum: num(6000)},
		{name: "PRODUCT", formula: `=PRODUCT(2, 3, 5)`, wantNum: num(30)},
		{name: "SUMPRODUCT", formula: `=SUMPRODUCT('Q1 Data'!D2:D5, 'Q1 Data'!E2:E5)`, wantNum: num(13700)},
		{name: "LARGE", formula: `=LARGE('Q1 Data'!F2:F5, 2)`, wantNum: num(5000)},
		{name: "SMALL", formula: `=SMALL('Q1 Data'!F2:F5, 2)`, wantNum: num(1500)},
		{name: "RANK", formula: `=RANK(5000, 'Q1 Data'!F2:F5)`, wantNum: num(2)},

		// 2. Math & Rounding
		{name: "ROUND", formula: `=ROUND(3.14159, 2)`, wantNum: num(3.14)},
		{name: "ROUNDUP", formula: `=ROUNDUP(3.141, 2)`, wantNum: num(3.15)},
		{name: "ROUNDDOWN", formula: `=ROUNDDOWN(3.149, 2)`, wantNum: num(3.14)},
		{name: "INT negative", formula: `=INT(-3.2)`, wantNum: num(-4)},
		{name: "TRUNC negative", formula: `=TRUNC(-3.9)`, wantNum: num(-3)},
		{name: "ABS", formula: `=ABS(-42.5)`, wantNum: num(42.5)},
		{name: "MOD", formula: `=MOD(17, 5)`, wantNum: num(2)},
		{name: "POWER & ^", formula: `=POWER(2, 5) + 3^2`, wantNum: num(41)},
		{name: "SQRT", formula: `=SQRT(144)`, wantNum: num(12)},
		{name: "EXP & LN", formula: `=ROUND(LN(EXP(2.5)), 4)`, wantNum: num(2.5)},
		{name: "LOG base 2", formula: `=LOG(64, 2)`, wantNum: num(6)},
		{name: "LOG10", formula: `=LOG10(1000)`, wantNum: num(3)},
		{name: "SIGN", formula: `=SIGN(-99)`, wantNum: num(-1)},
		{name: "PI & %", formula: `=ROUND(PI()*100%, 4)`, wantNum: num(3.1416)},

		// 3. Logical & Error Handling
		{name: "IF", formula: `=IF(SUM(B1:D1)>1000, "盈利", "亏损")`, wantStr: str("盈利")},
		{name: "IFS", formula: `=IFS(1>2, "A", 3=3, "B", TRUE, "C")`, wantStr: str("B")},
		{name: "AND & OR & NOT", formula: `=AND(10>5, OR(FALSE, NOT(FALSE)))`, wantB: bl(true)},
		{name: "XOR", formula: `=XOR(TRUE, FALSE, TRUE)`, wantB: bl(false)},
		{name: "IFERROR catches DIV/0", formula: `=IFERROR(10/0, 999)`, wantNum: num(999)},
		{name: "IFNA catches N/A", formula: `=IFNA(VLOOKUP("S999", 'Q1 Data'!A2:F5, 6, FALSE), -1)`, wantNum: num(-1)},
		{name: "ISBLANK", formula: `=ISBLANK('Q1 Data'!D6)`, wantB: bl(true)},
		{name: "ISNUMBER & ISTEXT", formula: `=AND(ISNUMBER(123), ISTEXT("abc"))`, wantB: bl(true)},
		{name: "ISERROR", formula: `=ISERROR(1/0)`, wantB: bl(true)},
		{name: "SWITCH", formula: `=SWITCH("EMEA", "APAC", 1, "EMEA", 2, 9)`, wantNum: num(2)},
		{name: "CHOOSE", formula: `=CHOOSE(2, "一", "二", "三")`, wantStr: str("二")},

		// 4. Lookup & Reference
		{name: "VLOOKUP exact", formula: `=VLOOKUP("S103", 'Q1 Data'!$A$2:$F$5, 6, FALSE)`, wantNum: num(6000)},
		{name: "HLOOKUP exact", formula: `=HLOOKUP("Price", 'Q1 Data'!A1:F5, 3, FALSE)`, wantNum: num(250)},
		{name: "XLOOKUP found", formula: `=_xlfn.XLOOKUP("S102", 'Q1 Data'!A2:A5, 'Q1 Data'!C2:C5, "未知")`, wantStr: str("Cloud Enterprise")},
		{name: "XLOOKUP fallback", formula: `=XLOOKUP("S888", 'Q1 Data'!A2:A5, 'Q1 Data'!C2:C5, "未命中")`, wantStr: str("未命中")},
		{name: "INDEX & MATCH", formula: `=INDEX('Q1 Data'!F2:F5, MATCH("S104", 'Q1 Data'!A2:A5, 0))`, wantNum: num(1500)},
		{name: "ROW & COLUMN", formula: `=ROW('Q1 Data'!C5)*10 + COLUMN('Q1 Data'!C5)`, wantNum: num(53)},
		{name: "ROWS & COLUMNS", formula: `=ROWS('Q1 Data'!A2:F5)*10 + COLUMNS('Q1 Data'!A2:F5)`, wantNum: num(46)},

		// 5. Conditional Aggregates (*IF / *IFS)
		{name: "SUMIF", formula: `=SUMIF('Q1 Data'!B2:B5, "APAC", 'Q1 Data'!F2:F5)`, wantNum: num(7200)},
		{name: "SUMIFS wildcard & >=", formula: `=SUMIFS('Q1 Data'!F2:F5, 'Q1 Data'!B2:B5, "APAC", 'Q1 Data'!C2:C5, "*Cloud*", 'Q1 Data'!D2:D5, ">=15")`, wantNum: num(6000)},
		{name: "COUNTIF", formula: `=COUNTIF('Q1 Data'!B2:B6, "APAC")`, wantNum: num(3)},
		{name: "COUNTIFS", formula: `=COUNTIFS('Q1 Data'!B2:B5, "<>AMER", 'Q1 Data'!F2:F5, ">2000")`, wantNum: num(2)},
		{name: "AVERAGEIF", formula: `=AVERAGEIF('Q1 Data'!B2:B5, "APAC", 'Q1 Data'!F2:F5)`, wantNum: num(3600)},
		{name: "AVERAGEIFS", formula: `=AVERAGEIFS('Q1 Data'!E2:E5, 'Q1 Data'!C2:C5, "Cloud*")`, wantNum: num(190)},
		{name: "MINIFS", formula: `=MINIFS('Q1 Data'!F2:F5, 'Q1 Data'!B2:B5, "APAC")`, wantNum: num(1200)},
		{name: "MAXIFS", formula: `=MAXIFS('Q1 Data'!F2:F5, 'Q1 Data'!B2:B5, "APAC")`, wantNum: num(6000)},

		// 6. Financial
		{name: "NPV", formula: `=NPV(0.1, B1:D1) + A1`, wantNum: num(227.648385), tol: 1e-4},
		{name: "IRR", formula: `=IRR(A1:D1)`, wantNum: num(0.216478), tol: 1e-4},
		{name: "PMT", formula: `=PMT(0.05/12, 12, 12000)`, wantNum: num(-1027.2898), tol: 1e-2},
		{name: "PV", formula: `=PV(0.05/12, 12, -1027.2898)`, wantNum: num(12000.0), tol: 1e-1},
		{name: "FV", formula: `=FV(0.1, 2, 0, -1000)`, wantNum: num(1210.0), tol: 1e-4},
		{name: "RATE", formula: `=RATE(12, -1027.2898, 12000)*12`, wantNum: num(0.05), tol: 1e-3},

		// 7. Text (with Chinese Unicode & Excel semantics)
		{name: "CONCAT & &", formula: `=CONCAT("营收", ":", 120) & "万"`, wantStr: str("营收:120万")},
		{name: "CONCATENATE", formula: `=CONCATENATE("A", "-", "B")`, wantStr: str("A-B")},
		{name: "TEXTJOIN", formula: `=TEXTJOIN(" / ", TRUE, "华东", "", "华北", "华南")`, wantStr: str("华东 / 华北 / 华南")},
		{name: "LEFT & RIGHT & MID CJK", formula: `=LEFT("云计算事业部", 3) & "-" & MID("云计算事业部", 4, 2) & "-" & RIGHT("云计算事业部", 1)`, wantStr: str("云计算-事业-部")},
		{name: "LEN & TRIM", formula: `=LEN(TRIM("  AI   工坊  "))`, wantNum: num(5)},
		{name: "UPPER LOWER PROPER", formula: `=UPPER("ab") & "|" & LOWER("CD") & "|" & PROPER("hello world")`, wantStr: str("AB|cd|Hello World")},
		{name: "SUBSTITUTE & REPLACE", formula: `=REPLACE(SUBSTITUTE("2025-Q1-Q1", "Q1", "Q4", 2), 1, 4, "2026")`, wantStr: str("2026-Q1-Q4")},
		{name: "FIND & SEARCH", formula: `=FIND("事业", "云计算事业部")*10 + SEARCH("cloud*", "AI Cloud Studio")`, wantNum: num(44)},
		{name: "TEXT & VALUE & REPT", formula: `=TEXT(VALUE("1234.5"), "¥#,##0.00") & " " & REPT("★", 2)`, wantStr: str("¥1,234.50 ★★")},

		// 8. Date & Time
		{name: "DATE YEAR MONTH DAY", formula: `=YEAR(DATE(2026,12,20))*10000 + MONTH(DATE(2026,12,20))*100 + DAY(DATE(2026,12,20))`, wantNum: num(20261220)},
		{name: "EDATE & EOMONTH & DAYS", formula: `=DAYS(EOMONTH(DATE(2026,1,15), 1), EDATE(DATE(2026,1,15), 1))`, wantNum: num(13)}, // 2026-02-28 minus 2026-02-15 = 13
		{name: "TODAY & NOW valid", formula: `=AND(TODAY()>45000, NOW()>=TODAY())`, wantB: bl(true)},
	}

	rows := make([][]any, len(cases))
	for i, tc := range cases {
		rows[i] = []any{tc.name, tc.formula}
	}
	if _, err := h.AgentUpdate(map[string]any{
		"edits": []any{
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Sheet1",
				"topLeft": "A3",
				"rows":    rows,
			},
		},
	}); err != nil {
		t.Fatalf("write formula test matrix: %v", err)
	}

	endRow := 3 + len(cases) - 1
	res, err := h.AgentRead(map[string]any{
		"kind":  "readCells",
		"sheet": "Sheet1",
		"range": "A3:B" + strconvItoa(endRow),
	}, nil)
	if err != nil {
		t.Fatalf("read formula matrix: %v", err)
	}
	outRows := res["rows"].([][]any)
	for i, tc := range cases {
		got := outRows[i][1]
		tol := tc.tol
		if tol == 0 {
			tol = 1e-6
		}
		if tc.wantNum != nil {
			assertAlmostEqual(t, tc.name, got, *tc.wantNum, tol)
		} else if tc.wantStr != nil {
			if got != *tc.wantStr {
				t.Fatalf("%s: got %#v, want %q", tc.name, got, *tc.wantStr)
			}
		} else if tc.wantB != nil {
			if got != *tc.wantB {
				t.Fatalf("%s: got %#v, want %v", tc.name, got, *tc.wantB)
			}
		}
	}

	// Test Cycle Detection (#CYCLE!) + #NAME? + #REF! + #DIV/0!
	if _, err := h.AgentUpdate(map[string]any{
		"edits": []any{
			map[string]any{
				"kind":    "writeCells",
				"sheet":   "Sheet1",
				"topLeft": "F1",
				"rows": [][]any{
					{"=G1+1", "=F1+1"},              // 2-cell cycle F1 <-> G1
					{"=F2+10", "=IFERROR(G2, 123)"}, // self-cycle F2 + IFERROR-wrapped cycle G2<->H2
					{"=UNKNOWN_FUNC(1)", "=MissingSheet!A1"},
				},
			},
			map[string]any{"kind": "setCell", "sheet": "Sheet1", "cell": "H2", "formula": "=G2"},
		},
	}); err != nil {
		t.Fatalf("write cycle & error cells: %v", err)
	}

	errRead, err := h.AgentRead(map[string]any{"sheet": "Sheet1", "range": "F1:H3"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	eCells := errRead["cells"].(map[string]any)
	for _, cycRef := range []string{"F1", "G1", "F2", "G2", "H2"} {
		c := eCells[cycRef].(map[string]any)
		if c["v"] != "#CYCLE!" {
			t.Fatalf("expected %s to evaluate to #CYCLE!, got %+v", cycRef, c)
		}
	}
	if eCells["F3"].(map[string]any)["v"] != "#NAME?" {
		t.Fatalf("expected F3 #NAME?, got %+v", eCells["F3"])
	}
	if eCells["G3"].(map[string]any)["v"] != "#REF!" {
		t.Fatalf("expected G3 #REF!, got %+v", eCells["G3"])
	}

	// Test renameSheet rewrites cross-sheet formulas automatically
	if _, err := h.AgentUpdate(map[string]any{
		"kind":  "renameSheet",
		"sheet": "Q1 Data",
		"name":  "2026 明细",
	}); err != nil {
		t.Fatalf("renameSheet: %v", err)
	}
	afterRename, err := h.AgentRead(map[string]any{"sheet": "Sheet1", "range": "B3:B3"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b3 := afterRename["cells"].(map[string]any)["B3"].(map[string]any)
	assertAlmostEqual(t, "SUM after renameSheet", b3["v"], 13700, 1e-6)
	if !strings.Contains(b3["f"].(string), "2026 明细") {
		t.Fatalf("expected B3 formula rewritten to renamed sheet, got %v", b3["f"])
	}
}

func TestLegacyEditsJSONLMigrationExportImportAndHTTP(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sheet"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Write legacy folder with ONLY sheet/sheet.json + sheet/edits.jsonl (NO workbook.xlsx!)
	legacyMeta := `{"id":"123e4567-e89b-42d3-a456-426614174000","title":"Legacy SaaS Sheet","createdAt":"2026-12-19T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, "sheet", "sheet.json"), []byte(legacyMeta), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyEdits := strings.Join([]string{
		`{"revision":1,"v":1,"base":0,"ops":[{"kind":"addSheet","name":"Sheet1"}]}`,
		`{"revision":2,"v":1,"base":1,"ops":[{"kind":"writeCells","sheet":"Sheet1","topLeft":"A1","rows":[["Product","ARR","Seats"],["Core",120000,150],["Enterprise",380000,400],["Total","=SUM(B2:B3)","=SUM(C2:C3)"]]}]}`,
		`{"revision":3,"v":1,"base":2,"ops":[{"kind":"formatCells","sheet":"Sheet1","range":"A1:C1","format":{"bold":true,"bg":"#e3edfd"}},{"kind":"addChart","id":"c1","sheet":"Sheet1","type":"pie","title":"ARR 构成","range":"Sheet1!A1:B3"}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "sheet", "edits.jsonl"), []byte(legacyEdits), 0o644); err != nil {
		t.Fatal(err)
	}

	// Check before migration (legacy edits.jsonl valid)
	for _, f := range Check(dir) {
		if f.Level == "error" {
			t.Fatalf("unexpected pre-migration Check error: %+v", f)
		}
	}

	mutatedCount := 0
	h, err := NewHost(dir, func() { mutatedCount++ })
	if err != nil {
		t.Fatalf("NewHost legacy migration: %v", err)
	}
	defer h.Close()

	// workbook.xlsx MUST now exist on disk immediately!
	if st, err := os.Stat(filepath.Join(dir, WorkbookRelPath)); err != nil || st.Size() < 512 {
		t.Fatalf("expected migrated workbook.xlsx > 512B on disk, err=%v", err)
	}
	for _, f := range Check(dir) {
		if f.Level == "error" {
			t.Fatalf("unexpected post-migration Check error: %+v", f)
		}
	}

	// Verify migrated values & formulas
	rRes, err := h.AgentRead(map[string]any{"sheet": "Sheet1", "range": "A1:C4"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b4 := rRes["cells"].(map[string]any)["B4"].(map[string]any)
	assertAlmostEqual(t, "migrated B4 SUM", b4["v"], 500000, 1e-6)

	// 2. Test CSV & XLSX AgentExport + ImportCSV + ImportXLSX
	csvPath, err := h.AgentExport("csv", "Sheet1", "")
	if err != nil {
		t.Fatalf("AgentExport(csv): %v", err)
	}
	csvRaw, err := os.ReadFile(csvPath)
	if err != nil || !strings.Contains(string(csvRaw), "500000") || !strings.Contains(string(csvRaw), "550") {
		t.Fatalf("unexpected exported CSV:\n%s", string(csvRaw))
	}

	xlsxOutPath, err := h.AgentExport("xlsx", "", "")
	if err != nil {
		t.Fatalf("AgentExport(xlsx): %v", err)
	}
	exportedXLSX, err := os.ReadFile(xlsxOutPath)
	if err != nil || len(exportedXLSX) < 512 {
		t.Fatalf("unexpected exported XLSX: err=%v len=%d", err, len(exportedXLSX))
	}

	if err := h.ImportCSV("ImportedCSV", []byte("Region,Score\nNorth,88\nSouth,92\nAvg,=AVERAGE(B2:B3)\n")); err != nil {
		t.Fatalf("ImportCSV: %v", err)
	}
	if mutatedCount == 0 {
		t.Fatalf("expected onMutate callback triggered on ImportCSV")
	}
	csvRead, err := h.AgentRead(map[string]any{"sheet": "ImportedCSV", "range": "A1:B4"}, nil)
	if err != nil {
		t.Fatalf("read ImportedCSV: %v", err)
	}
	assertAlmostEqual(t, "ImportedCSV B4 AVERAGE", csvRead["cells"].(map[string]any)["B4"].(map[string]any)["v"], 90, 1e-6)

	// ImportXLSX into a brand-new host
	dir2 := t.TempDir()
	if err := Scaffold(dir2, "Import Target"); err != nil {
		t.Fatal(err)
	}
	h2, err := NewHost(dir2)
	if err != nil {
		t.Fatal(err)
	}
	defer h2.Close()
	if err := h2.ImportXLSX(exportedXLSX); err != nil {
		t.Fatalf("ImportXLSX: %v", err)
	}
	impRead, err := h2.AgentRead(map[string]any{"sheet": "Sheet1", "range": "B4:C4"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertAlmostEqual(t, "ImportXLSX B4", impRead["cells"].(map[string]any)["B4"].(map[string]any)["v"], 500000, 1e-6)

	// 3. Test PageSend read-only guard & ServeAPI HTTP endpoints
	roAns := h2.PageSend(map[string]any{
		"edits": []any{map[string]any{"kind": "addSheet", "name": "Blocked"}},
	}, Viewer{ID: "guest", Name: "Guest", CanEdit: false})
	if roAns["kind"] != "refused" || roAns["refusal"] != "notWriter" {
		t.Fatalf("expected notWriter refusal for CanEdit=false, got %+v", roAns)
	}

	expAns := h2.PageRead(map[string]any{"kind": "export", "format": "xlsx"}, Viewer{ID: "guest", CanEdit: false})
	if expAns["kind"] != "export" {
		t.Fatalf("expected PageRead export to succeed for guest, got %+v", expAns)
	}
	rawDec, err := base64.StdEncoding.DecodeString(expAns["base64"].(string))
	if err != nil || len(rawDec) < 512 {
		t.Fatalf("expected valid base64 xlsx from PageRead export")
	}

	// ServeAPI GET _api/sheet/export?format=csv&sheet=Sheet1
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/_api/sheet/export?format=csv&sheet=Sheet1", nil)
	rec := httptest.NewRecorder()
	handled, _, err := h2.ServeAPI("_api/sheet/export", rec, req, Viewer{ID: "owner", CanEdit: true, IsOwner: true})
	if err != nil || !handled || rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "500000") {
		t.Fatalf("ServeAPI export failed: handled=%v err=%v code=%d body=%s", handled, err, rec.Code, rec.Body.String())
	}

	// 4. Delete workbook.xlsx and reopen -> recovery from sheet/edits.jsonl must regenerate workbook.xlsx!
	_ = os.Remove(filepath.Join(dir2, WorkbookRelPath))
	h3, err := NewHost(dir2)
	if err != nil {
		t.Fatalf("reopen after deleting workbook.xlsx: %v", err)
	}
	defer h3.Close()
	if st, err := os.Stat(filepath.Join(dir2, WorkbookRelPath)); err != nil || st.Size() < 512 {
		t.Fatalf("expected workbook.xlsx regenerated on reopen, err=%v", err)
	}
	recRead, err := h3.AgentRead(map[string]any{"sheet": "Sheet1", "range": "B4"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertAlmostEqual(t, "regenerated B4", recRead["cells"].(map[string]any)["B4"].(map[string]any)["v"], 500000, 1e-6)
}

func TestEditorHTMLSelfOwnedChineseAndSkinReady(t *testing.T) {
	html := EditorHTML()
	if len(html) < 50*1024 || len(html) > 140*1024 {
		t.Fatalf("unexpected EditorHTML size %d bytes (expected ~85-130 KB)", len(html))
	}
	for _, want := range []string{
		`<html lang="zh-CN">`,
		`<canvas id="grid-canvas"`,
		`--bg`,
		`--surface`,
		`--accent`,
		`data-al-skin`,
		`MutationObserver`,
		`新建工作表`,
		`插入图表`,
		`局域网共享`,
		`lo-rail-mount`,
		`求和`,
		`平均值`,
		`计数`,
		`_api/events`,
		`_api/comments`,
		`_api/share`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("EditorHTML missing expected token %q", want)
		}
	}
	// Verify zero external CDN dependencies
	lower := strings.ToLower(html)
	if strings.Contains(lower, `src="http`) || strings.Contains(lower, `href="http`) {
		t.Fatalf("EditorHTML must be 100%% offline self-contained with zero external CDN links")
	}

	// Ensure StateSnapshot JSON marshals cleanly
	dir := t.TempDir()
	_ = Scaffold(dir, "UI Snapshot")
	h, err := NewHost(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if _, err := json.Marshal(h.StateSnapshot()); err != nil {
		t.Fatalf("StateSnapshot json.Marshal: %v", err)
	}
}

func strconvItoa(n int) string {
	return jsonNumberString(n)
}

func jsonNumberString(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
