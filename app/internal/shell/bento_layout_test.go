package shell

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/theme"
)

func assertNoBentoOverlaps(t *testing.T, res BentoLayoutResult) {
	t.Helper()
	// 1. Grid-cell overlap check
	cells := map[[2]int]string{}
	for _, p := range res.Placements {
		if p.Col < 0 || p.Row < 0 || p.ColSpan < 1 || p.RowSpan < 1 {
			t.Fatalf("invalid grid bounds for %q: %+v", p.ID, p)
		}
		if p.Col+p.ColSpan > res.Cols {
			t.Fatalf("tile %q overflows cols (%d+%d > %d)", p.ID, p.Col, p.ColSpan, res.Cols)
		}
		for r := p.Row; r < p.Row+p.RowSpan; r++ {
			for c := p.Col; c < p.Col+p.ColSpan; c++ {
				k := [2]int{r, c}
				if prev, dup := cells[k]; dup {
					t.Fatalf("grid cell (%d,%d) overlapped by %q and %q", r, c, prev, p.ID)
				}
				cells[k] = p.ID
			}
		}
		// 2. Pixel bounds check (must fit cleanly inside [0, res.Width])
		if p.X < -0.01 || p.Y < -0.01 || p.W <= 0 || p.H <= 0 {
			t.Fatalf("invalid pixel rect for %q: %+v", p.ID, p)
		}
		if p.X+p.W > res.Width+0.5 {
			t.Fatalf("tile %q overflows availWidth (%.2f+%.2f > %.2f)", p.ID, p.X, p.W, res.Width)
		}
	}
	// 3. Pairwise pixel AABB overlap check
	for i := 0; i < len(res.Placements); i++ {
		a := res.Placements[i]
		for j := i + 1; j < len(res.Placements); j++ {
			b := res.Placements[j]
			overlapX := a.X < b.X+b.W-0.01 && b.X < a.X+a.W-0.01
			overlapY := a.Y < b.Y+b.H-0.01 && b.Y < a.Y+a.H-0.01
			if overlapX && overlapY {
				t.Fatalf("pixel overlap between %q (%+v) and %q (%+v)", a.ID, a, b.ID, b)
			}
		}
	}
}

func TestBentoBreakpointsAll4Tiers(t *testing.T) {
	cases := []struct {
		width    float32
		wantTier BentoTier
		wantCols int
	}{
		{360, BentoCompact, 1},
		{479, BentoCompact, 1},
		{480, BentoMedium, 2},
		{560, BentoMedium, 2},
		{767, BentoMedium, 2},
		{768, BentoWide, 3},
		{820, BentoWide, 3},
		{1023, BentoWide, 3},
		{1024, BentoUltra, 4},
		{1120, BentoUltra, 4},
	}
	for _, tc := range cases {
		gotTier := bentoTierForWidth(tc.width)
		gotCols := bentoColsForWidth(tc.width)
		if gotTier != tc.wantTier || gotCols != tc.wantCols {
			t.Fatalf("width=%.0f: got (%v, %d cols), want (%v, %d cols)", tc.width, gotTier, gotCols, tc.wantTier, tc.wantCols)
		}
	}
}

func TestParseBentoAreasValidAndInvalid(t *testing.T) {
	areas, cols, rows, err := ParseBentoAreas([]string{
		"stats about hero hero",
		"stats list  list actions",
		".     list  list actions",
	})
	if err != nil {
		t.Fatalf("ParseBentoAreas valid template failed: %v", err)
	}
	if cols != 4 || rows != 3 {
		t.Fatalf("got %dx%d, want 4x3", cols, rows)
	}
	check := func(name string, col, row, cSpan, rSpan int) {
		ar, ok := areas[name]
		if !ok {
			t.Fatalf("missing area %q", name)
		}
		if ar.Col != col || ar.Row != row || ar.ColSpan != cSpan || ar.RowSpan != rSpan {
			t.Fatalf("area %q = %+v, want col=%d row=%d cSpan=%d rSpan=%d", name, ar, col, row, cSpan, rSpan)
		}
	}
	check("stats", 0, 0, 1, 2)
	check("about", 1, 0, 1, 1)
	check("hero", 2, 0, 2, 1)
	check("list", 1, 1, 2, 2)
	check("actions", 3, 1, 1, 2)

	// Ragged rows rejected
	if _, _, _, err := ParseBentoAreas([]string{"a b c", "a b"}); err == nil {
		t.Fatalf("expected error for ragged area template")
	}
	// L-shaped area rejected
	if _, _, _, err := ParseBentoAreas([]string{"a a b", "a c b"}); err == nil {
		t.Fatalf("expected error for L-shaped non-rectangular area")
	}
	// Disconnected duplicate area rejected
	if _, _, _, err := ParseBentoAreas([]string{"a b a"}); err == nil {
		t.Fatalf("expected error for disconnected duplicate area")
	}
	// Empty template rejected
	if _, _, _, err := ParseBentoAreas(nil); err == nil {
		t.Fatalf("expected error for empty template")
	}
}

func TestSolveBentoLayoutModeANamedAreasAll4Breakpoints(t *testing.T) {
	spec := BentoSpec{
		Gap:       12,
		RowHeight: 100,
		Areas: map[BentoTier][]string{
			BentoUltra: {
				"stats about hero hero",
				"stats list  list actions",
			},
			BentoWide: {
				"stats hero hero",
				"about list actions",
			},
			BentoMedium: {
				"hero  hero",
				"stats about",
				"list  actions",
			},
			BentoCompact: {
				"hero",
				"stats",
				"about",
				"list",
				"actions",
			},
		},
		Tiles: []BentoTile{
			{ID: "stats"},
			{ID: "about"},
			{ID: "hero"},
			{ID: "list"},
			{ID: "actions"},
		},
	}

	for _, tc := range []struct {
		w        float32
		wantTier BentoTier
		wantCols int
		wantRows int
	}{
		{360, BentoCompact, 1, 5},
		{560, BentoMedium, 2, 3},
		{820, BentoWide, 3, 2},
		{1120, BentoUltra, 4, 2},
	} {
		res := SolveBentoLayout(spec, tc.w)
		if !res.UsedAreas {
			t.Fatalf("w=%.0f: expected Mode A (UsedAreas=true)", tc.w)
		}
		if res.Tier != tc.wantTier || res.Cols != tc.wantCols || res.Rows != tc.wantRows {
			t.Fatalf("w=%.0f: got tier=%v cols=%d rows=%d, want %v %d %d", tc.w, res.Tier, res.Cols, res.Rows, tc.wantTier, tc.wantCols, tc.wantRows)
		}
		if len(res.Placements) != 5 {
			t.Fatalf("w=%.0f: got %d placements, want 5", tc.w, len(res.Placements))
		}
		assertNoBentoOverlaps(t, res)

		wantH := float32(tc.wantRows)*100 + float32(tc.wantRows-1)*12
		if math.Abs(float64(res.Height-wantH)) > 0.01 {
			t.Fatalf("w=%.0f: height=%.2f want %.2f", tc.w, res.Height, wantH)
		}
	}

	// Verify exact geometry on Ultra (1120px, 4 cols, gap 12): colW = (1120 - 36)/4 = 271
	ultra := SolveBentoLayout(spec, 1120)
	byID := map[string]BentoPlacement{}
	for _, p := range ultra.Placements {
		byID[p.ID] = p
	}
	if byID["stats"].RowSpan != 2 || math.Abs(float64(byID["stats"].H-212)) > 0.01 {
		t.Fatalf("stats tall span mismatch: %+v", byID["stats"])
	}
	if byID["hero"].Col != 2 || byID["hero"].ColSpan != 2 || math.Abs(float64(byID["hero"].W-(2*271+12))) > 0.1 {
		t.Fatalf("hero wide span mismatch: %+v", byID["hero"])
	}
}

func TestSolveBentoLayoutModeBGreedyBinPackZeroOverlapsAndOrphanStretch(t *testing.T) {
	spec := BentoSpec{
		Gap:       12,
		RowHeight: 96,
		Tiles: []BentoTile{
			{ID: "hero", PrefCols: 2, MinCols: 1, RowSpan: 2},
			{ID: "m1", PrefCols: 1, MinCols: 1, RowSpan: 1},
			{ID: "m2", PrefCols: 1, MinCols: 1, RowSpan: 1},
			{ID: "m3", PrefCols: 2, MinCols: 1, RowSpan: 1},
			{ID: "tail", PrefCols: 1, MinCols: 1, RowSpan: 1},
		},
	}

	for _, w := range []float32{360, 560, 820, 1120} {
		res := SolveBentoLayout(spec, w)
		if res.UsedAreas {
			t.Fatalf("w=%.0f: expected Mode B (UsedAreas=false)", w)
		}
		if len(res.Placements) != len(spec.Tiles) {
			t.Fatalf("w=%.0f: got %d placements, want %d", w, len(res.Placements), len(spec.Tiles))
		}
		assertNoBentoOverlaps(t, res)

		// Verify zero orphan gaps: every row is 100% filled across all cols.
		rowFilled := make([]int, res.Rows)
		for _, p := range res.Placements {
			for rr := p.Row; rr < p.Row+p.RowSpan; rr++ {
				rowFilled[rr] += p.ColSpan
			}
		}
		for rr, filled := range rowFilled {
			if filled != res.Cols {
				t.Fatalf("w=%.0f row %d has orphan gap: filled=%d want %d (placements=%+v)", w, rr, filled, res.Cols, res.Placements)
			}
		}
	}

	// Verify trailing solo tile in 3-col Wide stretches to full 3 cols (zero orphan gap).
	fourTileSpec := BentoSpec{
		Gap: 10,
		Tiles: []BentoTile{
			{ID: "t1", PrefCols: 1},
			{ID: "t2", PrefCols: 1},
			{ID: "t3", PrefCols: 1},
			{ID: "solo", PrefCols: 1},
		},
	}
	rWide := SolveBentoLayout(fourTileSpec, 820)
	assertNoBentoOverlaps(t, rWide)
	solo := rWide.Placements[3]
	if solo.Row != 1 || solo.Col != 0 || solo.ColSpan != 3 {
		t.Fatalf("expected trailing solo tile to stretch to 3 cols on row 1, got %+v", solo)
	}

	// Verify 3 equal tiles in 4-col Ultra stretch cleanly so row 0 has zero orphan gap.
	threeTileSpec := BentoSpec{
		Gap: 10,
		Tiles: []BentoTile{
			{ID: "a", PrefCols: 1},
			{ID: "b", PrefCols: 1},
			{ID: "c", PrefCols: 1},
		},
	}
	r3 := SolveBentoLayout(threeTileSpec, 1120)
	assertNoBentoOverlaps(t, r3)
	sumCols := 0
	for _, p := range r3.Placements {
		sumCols += p.ColSpan
	}
	if sumCols != 4 {
		t.Fatalf("expected 3 tiles in 4-col row to absorb orphan column (sum=4), got sum=%d (%+v)", sumCols, r3.Placements)
	}
}

func TestCurrentSurfaceWidthBoardAndFloatingCard(t *testing.T) {
	e := newEnv(t)

	// 1. HostBoard default fallback = 1040 -> BentoUltra (4 cols)
	e.s.renderWithSurfaceHost(HostBoard, func() {
		w := e.s.currentSurfaceWidth()
		if w != bentoDefaultBoardWidth || bentoTierForWidth(w) != BentoUltra {
			t.Fatalf("default board width=%.0f tier=%v, want 1040 ultra", w, bentoTierForWidth(w))
		}
	})

	// 2. HostBoard with Console bounds + open sidebars dynamically reduces available width
	e.s.console.normalBounds = rect{Width: 1180, Height: 760}
	e.s.console.view = cViewChat
	e.s.console.subrailOpen = true
	e.s.console.rightDrawerOpen = false
	e.s.renderWithSurfaceHost(HostBoard, func() {
		w := e.s.currentSurfaceWidth()
		// 1180 - (20 + 238 - 10) = 932 -> BentoWide (3 cols)
		if bentoTierForWidth(w) != BentoWide {
			t.Fatalf("board with subrail open: width=%.0f tier=%v, want BentoWide", w, bentoTierForWidth(w))
		}
	})
	e.s.console.rightDrawerOpen = true
	e.s.renderWithSurfaceHost(HostBoard, func() {
		w := e.s.currentSurfaceWidth()
		// 932 - 372 = 560 -> BentoMedium (2 cols)
		if bentoTierForWidth(w) != BentoMedium {
			t.Fatalf("board with subrail + right drawer: width=%.0f tier=%v, want BentoMedium", w, bentoTierForWidth(w))
		}
	})
	e.s.console.normalBounds = rect{}
	e.s.console.rightDrawerOpen = false

	// 3. HostFloatingCard fallback = 460 -> BentoCompact (1 col)
	e.s.renderWithSurfaceHost(HostFloatingCard, func() {
		w := e.s.currentSurfaceWidth()
		if w != bentoDefaultCardWidth || bentoTierForWidth(w) != BentoCompact {
			t.Fatalf("default card width=%.0f tier=%v, want 460 compact", w, bentoTierForWidth(w))
		}
	})

	// 4. HostFloatingCard reads live open floating card placed width (560 -> Medium, 820 -> Wide)
	f := e.s.openFragment("surface:automations", nil, "test")
	r560 := rect{Width: 560, Height: 600}
	f.placed = &r560
	e.s.renderWithSurfaceHost(HostFloatingCard, func() {
		w := e.s.currentSurfaceWidth()
		if w != 560 || bentoTierForWidth(w) != BentoMedium {
			t.Fatalf("560px floating card width=%.0f tier=%v, want 560 medium", w, bentoTierForWidth(w))
		}
	})
	r820 := rect{Width: 820, Height: 600}
	f.placed = &r820
	e.s.renderWithSurfaceHost(HostFloatingCard, func() {
		w := e.s.currentSurfaceWidth()
		if w != 820 || bentoTierForWidth(w) != BentoWide {
			t.Fatalf("820px floating card width=%.0f tier=%v, want 820 wide", w, bentoTierForWidth(w))
		}
	})
	e.s.closeFragment(f, "test")
}

func TestBentoGridLiveReflowAcrossBoardAndFloatingCard(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)

	// Seed real schedules, project, and calendar event for dual-host rendering.
	_, err := e.s.automationsCreate("每日早报", "daily", "0 9 * * *", "汇总今日重点")
	if err != nil {
		t.Fatalf("automationsCreate: %v", err)
	}
	proj, err := e.s.mem.CreateProjectSpace("bento-p1", "Bento 响应式引擎", "general", "Board 与悬浮卡统一自适应排版")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	now := e.data.Now()
	_, err = e.data.Calendar.Add(apps.NewCalendarEvent{
		Title:    "Bento 架构评审",
		StartAt:  time.Date(now.Year(), now.Month(), now.Day(), 10, 0, 0, 0, now.Location()),
		EndAt:    time.Date(now.Year(), now.Month(), now.Day(), 11, 0, 0, 0, now.Location()),
		Category: "meeting",
	})
	if err != nil {
		t.Fatalf("Calendar.Add: %v", err)
	}

	// 1. Test unified Bento grid (both fixed-row canvas & auto-height flow) at all 4 widths
	for _, tc := range []struct {
		w        float32
		wantTier BentoTier
		wantCols int
	}{
		{360, BentoCompact, 1},
		{560, BentoMedium, 2},
		{820, BentoWide, 3},
		{1120, BentoUltra, 4},
	} {
		var observedTier BentoTier
		var observedCols int
		tt := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
			e.s.renderBentoGrid("test-canvas", BentoSpec{
				Gap:       10,
				RowHeight: 72,
				Tiles: []BentoTile{
					{ID: "t1", Render: func(p BentoPlacement) {
						observedTier = p.Tier
						observedCols = p.Cols
						ui.Text(fmt.Sprintf("T1-%s-%d", p.Tier, p.Cols)).Style(style.FontSize(12))
					}},
					{ID: "t2", Render: func(p BentoPlacement) { ui.Text("T2").Style(style.FontSize(12)) }},
					{ID: "t3", Render: func(p BentoPlacement) { ui.Text("T3").Style(style.FontSize(12)) }},
					{ID: "t4", Render: func(p BentoPlacement) { ui.Text("T4").Style(style.FontSize(12)) }},
				},
			})
		}), tc.w, 600)
		settle(tt)
		if observedTier != tc.wantTier || observedCols != tc.wantCols {
			t.Fatalf("canvas w=%.0f: observed (%v, %d cols), want (%v, %d cols)", tc.w, observedTier, observedCols, tc.wantTier, tc.wantCols)
		}
		wantTag := fmt.Sprintf("T1-%s-%d", tc.wantTier, tc.wantCols)
		if !strings.Contains(strings.Join(tt.Texts(), " | "), wantTag) {
			t.Fatalf("canvas w=%.0f missing %q; texts=%q", tc.w, wantTag, tt.Texts())
		}
	}

	// 2. Real Dual-Host Page Reflow: 任务 (Board 1120px vs Medium Card 560px vs Compact Card 360px)
	for _, hostCase := range []struct {
		name string
		host SurfaceHost
		w    float32
	}{
		{"Board-Ultra", HostBoard, 1120},
		{"Card-Medium", HostFloatingCard, 560},
		{"Card-Compact", HostFloatingCard, 360},
	} {
		tt := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
			e.s.renderWithSurfaceHost(hostCase.host, func() {
				e.s.consoleAutomationsView()
			})
		}), hostCase.w, 680)
		settle(tt)
		joined := strings.Join(tt.Texts(), " | ")
		for _, want := range []string{"运行中任务", "快捷模板", "每日早报"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("Tasks %s (w=%.0f) missing %q; texts=%q", hostCase.name, hostCase.w, want, joined)
			}
		}
	}

	// 3. Real Dual-Host Page Reflow: 项目列表 + 项目详情 + 成果库 + 日程 across Board & Compact Card
	for _, hostCase := range []struct {
		name string
		host SurfaceHost
		w    float32
	}{
		{"Board-Ultra", HostBoard, 1120},
		{"Card-Compact", HostFloatingCard, 360},
	} {
		// Projects list
		tp := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
			e.s.renderWithSurfaceHost(hostCase.host, func() {
				e.s.consoleProjectsView()
			})
		}), hostCase.w, 680)
		settle(tp)
		if !strings.Contains(strings.Join(tp.Texts(), " | "), "Bento 响应式引擎") {
			t.Fatalf("Projects %s missing seeded project", hostCase.name)
		}

		// Project Detail Overview (general Bento KPIs + checklist)
		td := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
			e.s.renderWithSurfaceHost(hostCase.host, func() {
				e.s.consoleProjectDetailFor(proj.ID)
			})
		}), hostCase.w, 680)
		settle(td)
		tdText := strings.Join(td.Texts(), " | ")
		for _, want := range []string{"挂载资料", "待办完成", "项目待办"} {
			if !strings.Contains(tdText, want) {
				t.Fatalf("ProjectDetail %s missing %q; texts=%q", hostCase.name, want, tdText)
			}
		}

		// Artifacts (成果库 summary strip + apps Bento grid)
		tr := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
			e.s.renderWithSurfaceHost(hostCase.host, func() {
				e.s.consoleResourcesView()
			})
		}), hostCase.w, 680)
		settle(tr)
		trText := strings.Join(tr.Texts(), " | ")
		for _, want := range []string{"内置工具应用", "交互产物卡片", "正式交付文档", "结构化数据表"} {
			if !strings.Contains(trText, want) {
				t.Fatalf("Resources %s missing %q; texts=%q", hostCase.name, want, trText)
			}
		}

		// Calendar (日程 summary strip + calendar grid)
		tc := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
			e.s.renderWithSurfaceHost(hostCase.host, func() {
				e.s.consoleCalendarView()
			})
		}), hostCase.w, 680)
		settle(tc)
		tcText := strings.Join(tc.Texts(), " | ")
		wantCal := []string{"日程日历", "待办清单", "会议纪要", "Bento 架构评审"}
		if hostCase.host == HostFloatingCard && hostCase.w < 720 {
			wantCal = []string{"日程", "里程碑", "待办", "纪要", "Bento 架构评审"}
		}
		for _, want := range wantCal {
			if !strings.Contains(tcText, want) {
				t.Fatalf("Calendar %s missing %q; texts=%q", hostCase.name, want, tcText)
			}
		}
	}
}

func TestBentoTileCollapseDemoteAndHide(t *testing.T) {
	spec := BentoSpec{
		Gap: 12,
		Tiles: []BentoTile{
			{
				ID:       "side",
				PrefCols: 1,
				Collapse: map[BentoTier]TileCollapse{
					BentoMedium:  CollapseDemote,
					BentoCompact: CollapseHide,
				},
			},
			{ID: "main", PrefCols: 2},
		},
	}

	// Ultra (4 cols): side stays first before main.
	rUltra := SolveBentoLayout(spec, 1120)
	if len(rUltra.Placements) != 2 || rUltra.Placements[0].ID != "side" || rUltra.Placements[1].ID != "main" {
		t.Fatalf("ultra expected [side, main], got %+v", rUltra.Placements)
	}

	// Medium (2 cols): side is demoted after main.
	rMed := SolveBentoLayout(spec, 600)
	if len(rMed.Placements) != 2 || rMed.Placements[0].ID != "main" || rMed.Placements[1].ID != "side" {
		t.Fatalf("medium expected [main, side] (demoted), got %+v", rMed.Placements)
	}
	if rMed.Placements[1].Row <= rMed.Placements[0].Row {
		t.Fatalf("demoted tile should sit on a lower row than main: %+v", rMed.Placements)
	}

	// Compact (1 col): side is hidden completely.
	rComp := SolveBentoLayout(spec, 400)
	if len(rComp.Placements) != 1 || rComp.Placements[0].ID != "main" {
		t.Fatalf("compact expected only [main] (side hidden), got %+v", rComp.Placements)
	}
}
