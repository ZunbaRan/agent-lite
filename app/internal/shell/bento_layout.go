package shell

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// ==================== ADAPTIVE BENTO GRID LAYOUT ENGINE ====================
//
// Pure-Go responsive Bento Grid solver + unified MyGo UI renderer supporting
// one declarative tile definition across BOTH L3 Board (3–4 cols) and torn-out
// or resized Floating Cards (1–2 cols).
//
// Breakpoints (matching 4-tier responsive Bento layout):
//   - BentoCompact :  < 480px     (1 col  — Mobile / Narrow Floating Card)
//   - BentoMedium  : 480–767px    (2 cols — Tablet / Medium Floating Card)
//   - BentoWide    : 768–1023px   (3 cols — Laptop / Narrow Board)
//   - BentoUltra   : >= 1024px    (4 cols — Desktop / Full Board)

const (
	bentoBreakMedium float32 = 480
	bentoBreakWide   float32 = 768
	bentoBreakUltra  float32 = 1024

	bentoDefaultBoardWidth float32 = 1040
	bentoDefaultCardWidth  float32 = 460
	bentoDefaultGap        float32 = 12
	bentoDefaultRowHeight  float32 = 120
)

// BentoTier identifies the active responsive breakpoint tier.
type BentoTier int

const (
	BentoCompact BentoTier = iota // < 480px, 1 col
	BentoMedium                   // 480–767px, 2 cols
	BentoWide                     // 768–1023px, 3 cols
	BentoUltra                    // >= 1024px, 4 cols
)

// String returns the canonical lowercase tier name.
func (t BentoTier) String() string {
	switch t {
	case BentoCompact:
		return "compact"
	case BentoMedium:
		return "medium"
	case BentoWide:
		return "wide"
	case BentoUltra:
		return "ultra"
	default:
		return "compact"
	}
}

// Cols returns the default number of grid columns for this tier (1..4).
func (t BentoTier) Cols() int {
	switch t {
	case BentoCompact:
		return 1
	case BentoMedium:
		return 2
	case BentoWide:
		return 3
	case BentoUltra:
		return 4
	default:
		return 1
	}
}

// bentoTierForWidth maps any container width in DIPs to its BentoTier.
func bentoTierForWidth(w float32) BentoTier {
	switch {
	case w >= bentoBreakUltra:
		return BentoUltra
	case w >= bentoBreakWide:
		return BentoWide
	case w >= bentoBreakMedium:
		return BentoMedium
	default:
		return BentoCompact
	}
}

// bentoColsForWidth returns the responsive column count (1..4) for width w.
func bentoColsForWidth(w float32) int {
	return bentoTierForWidth(w).Cols()
}

// ==================== MERGE-SAFE PER-SHELL WIDTH STATE ====================

type bentoExtState struct {
	overrideWidth float32
}

var (
	bentoExtMu sync.Mutex
	bentoExts  = map[*Shell]*bentoExtState{}
)

func bentoExt(s *Shell) *bentoExtState {
	bentoExtMu.Lock()
	st, ok := bentoExts[s]
	bentoExtMu.Unlock()
	if ok {
		return st
	}
	bentoExtMu.Lock()
	defer bentoExtMu.Unlock()
	if st, ok = bentoExts[s]; ok {
		return st
	}
	st = &bentoExtState{}
	bentoExts[s] = st
	return st
}

// withSurfaceWidth temporarily overrides s.currentSurfaceWidth() for the
// duration of fn (useful for nested split-pane containers and unit tests).
func (s *Shell) withSurfaceWidth(w float32, fn func()) {
	st := bentoExt(s)
	prev := st.overrideWidth
	st.overrideWidth = w
	defer func() { st.overrideWidth = prev }()
	fn()
}

// safeCurrentWindowWidth reads the active MyGo window width in DIPs when called
// inside a UI render/handler context, returning 0 safely when called outside a
// window (e.g. from background helpers or pure Go tests).
func safeCurrentWindowWidth() (w float32) {
	defer func() {
		if recover() != nil {
			w = 0
		}
	}()
	if c := ui.Current(); c != nil {
		return c.Size().Get().Width
	}
	return 0
}

// currentSurfaceWidth dynamically resolves the active container width in DIPs:
//   - Inside HostBoard: reads Console window inner width (accounting for open
//     sidebars/rails), falling back to 1040px.
//   - Inside HostFloatingCard: reads the live floating card's width, falling
//     back to 460px.
func (s *Shell) currentSurfaceWidth() float32 {
	if s == nil {
		return bentoDefaultBoardWidth
	}
	if ov := bentoExt(s).overrideWidth; ov > 0 {
		return ov
	}

	host := s.currentSurfaceHost()
	if host == HostFloatingCard {
		if w := safeCurrentWindowWidth(); w > 0 {
			if s.panel != nil {
				// Native floating card windows include 2*cardPad outer transparent
				// breathing room around the visible card frame.
				return max(260, w-float32(2*cardPad))
			}
			return w
		}
		// Headless / outside UI frame: inspect highest-z active floating card.
		var top *fragment
		for _, f := range s.frags.open {
			if f.stowed || f.autoStow {
				continue
			}
			if top == nil || f.z > top.z {
				top = f
			}
		}
		if top != nil {
			if top.win != nil {
				if b := top.win.Bounds(); b.Width > 0 {
					return max(260, float32(b.Width-2*cardPad))
				}
			}
			if top.placed != nil && top.placed.Width > 0 {
				return float32(top.placed.Width)
			}
			if top.userSize != nil && top.userSize[0] > 0 {
				return float32(top.userSize[0])
			}
		}
		return bentoDefaultCardWidth
	}

	// HostBoard: compute horizontal chrome currently occupying the Console window.
	sidebarW := float32(20) // console-body outer left+right margins (10 + 10)
	if s.console.view == cViewChat && s.console.subrailOpen {
		sidebarW += float32(consoleSubrailW) - 10 // left margin collapses to 0 when subrail is visible
	}
	if s.console.view == cViewChat && s.console.rightDrawerOpen {
		sidebarW += 372
	}
	if s.console.view == cViewChat && s.console.sideTaskPaneOpen {
		sidebarW += float32(consoleRightW)
	}
	if s.console.view == cViewSettings {
		sidebarW += 212
	}

	if w := safeCurrentWindowWidth(); w > 0 {
		if s.panel != nil {
			return max(300, w-sidebarW)
		}
		// In headless ui.NewTester views rendered directly without console chrome,
		// only deduct explicit sidebars when the full console shell is open.
		if s.console.open && sidebarW > 20 {
			return max(300, w-(sidebarW-20))
		}
		return w
	}
	if s.console.win != nil {
		if w, _ := s.console.win.Size(); w > 0 {
			return max(300, float32(w)-sidebarW)
		}
	}
	if s.console.normalBounds.Width > 0 {
		return max(300, float32(s.console.normalBounds.Width)-sidebarW)
	}
	return bentoDefaultBoardWidth
}

// currentBentoTier returns the active BentoTier for the current surface width.
func (s *Shell) currentBentoTier() BentoTier {
	return bentoTierForWidth(s.currentSurfaceWidth())
}

// ==================== PURE-GO BENTO LAYOUT SOLVER ====================

// TileCollapse declares how a BentoTile degrades at a given BentoTier.
type TileCollapse uint8

const (
	CollapseNone   TileCollapse = iota // Normal placement at this tier
	CollapseDemote                     // Move tile below primary tiles at this tier
	CollapseHide                       // Omit tile completely at this tier
)

// BentoTile declares one logical tile inside a BentoSpec.
type BentoTile struct {
	ID       string
	PrefCols int // preferred column span in Mode B bin-packing (default 1)
	MinCols  int // minimum column span in Mode B bin-packing (default 1)
	RowSpan  int // row span in row units (default 1)
	Collapse map[BentoTier]TileCollapse
	Summary  func() // optional compact summary renderer
	Render   func(p BentoPlacement)
}

// inBentoStretchedCell is set while rendering a tile inside a stretched
// horizontal Bento row so depth-0 cards automatically match sibling heights.
var inBentoStretchedCell bool

// BentoSpec declaratively defines an adaptive Bento Grid across breakpoints.
type BentoSpec struct {
	// Areas optionally maps BentoTier -> CSS-like grid-template-areas rows
	// (Mode A), e.g.:
	//   BentoUltra: {"kpi1 kpi2 kpi3 kpi4", "main main main quick"}
	// Use "." for intentionally empty cells. When Areas is nil or lacks a valid
	// entry for the active tier, SolveBentoLayout automatically uses Mode B
	// (Greedy Bento Bin-Packing).
	Areas map[BentoTier][]string

	Tiles     []BentoTile
	Gap       float32 // inter-tile gap in DIPs (default 12)
	RowHeight float32 // >0 renders fixed-row absolute canvas; <=0 renders auto-height responsive flow
	Width     float32 // optional explicit width override (0 = s.currentSurfaceWidth())
	MaxCols   int     // optional cap on columns (0 = tier default 1..4)

	// NoStretchTrailing disables automatic trailing-row gap stretching in Mode B.
	// By default (false), trailing single-row tiles expand cleanly to avoid orphan gaps.
	NoStretchTrailing bool

	// MaxTileWidth caps the width of a single 1-column tile in DIPs (0 = unbounded).
	// Multi-column tiles are capped at ColSpan*MaxTileWidth + (ColSpan-1)*Gap so
	// uniform cards never stretch endlessly when the outer container widens.
	MaxTileWidth float32
}

// BentoAreaRect is a parsed named rectangle from a grid-template-areas template.
type BentoAreaRect struct {
	Name    string
	Col     int
	Row     int
	ColSpan int
	RowSpan int
}

// BentoPlacement is the exact solved geometry of one tile in DIPs and grid tracks.
type BentoPlacement struct {
	ID      string
	X, Y    float32
	W, H    float32
	Col     int
	Row     int
	ColSpan int
	RowSpan int
	Tier    BentoTier
	Cols    int
}

// BentoLayoutResult holds the complete solved layout for a BentoSpec at a width.
type BentoLayoutResult struct {
	Tier         BentoTier
	Cols         int
	Rows         int
	Width        float32
	Height       float32
	Gap          float32
	RowHeight    float32
	MaxTileWidth float32
	UsedAreas    bool
	Placements   []BentoPlacement
}

// ParseBentoAreas parses a CSS-like grid-template-areas string slice into exact
// rectangular area spans, validating consistent row widths and rejecting
// non-rectangular (L-shaped) or disconnected regions.
func ParseBentoAreas(rows []string) (map[string]BentoAreaRect, int, int, error) {
	var grid [][]string
	for _, raw := range rows {
		fields := strings.Fields(raw)
		if len(fields) == 0 {
			continue
		}
		grid = append(grid, fields)
	}
	if len(grid) == 0 {
		return nil, 0, 0, fmt.Errorf("bento areas: empty template")
	}
	numCols := len(grid[0])
	for r, row := range grid {
		if len(row) != numCols {
			return nil, 0, 0, fmt.Errorf("bento areas: row %d has %d cols, want %d", r, len(row), numCols)
		}
	}

	type bounds struct {
		minR, maxR int
		minC, maxC int
		count      int
	}
	seen := map[string]*bounds{}
	for r, row := range grid {
		for c, name := range row {
			if name == "." {
				continue
			}
			b, ok := seen[name]
			if !ok {
				seen[name] = &bounds{minR: r, maxR: r, minC: c, maxC: c, count: 1}
				continue
			}
			if r < b.minR {
				b.minR = r
			}
			if r > b.maxR {
				b.maxR = r
			}
			if c < b.minC {
				b.minC = c
			}
			if c > b.maxC {
				b.maxC = c
			}
			b.count++
		}
	}

	out := make(map[string]BentoAreaRect, len(seen))
	for name, b := range seen {
		rSpan := b.maxR - b.minR + 1
		cSpan := b.maxC - b.minC + 1
		if rSpan*cSpan != b.count {
			return nil, 0, 0, fmt.Errorf("bento areas: area %q is not a solid rectangle", name)
		}
		for r := b.minR; r <= b.maxR; r++ {
			for c := b.minC; c <= b.maxC; c++ {
				if grid[r][c] != name {
					return nil, 0, 0, fmt.Errorf("bento areas: area %q is non-contiguous at (%d,%d)", name, r, c)
				}
			}
		}
		out[name] = BentoAreaRect{
			Name:    name,
			Col:     b.minC,
			Row:     b.minR,
			ColSpan: cSpan,
			RowSpan: rSpan,
		}
	}
	return out, numCols, len(grid), nil
}

// SolveBentoLayout computes exact overlap-free DIP placements for spec at
// availWidth. Supports Mode A (named grid-template-areas per BentoTier) and
// Mode B (automatic greedy occupancy-matrix bin-packing with trailing-row
// orphan-gap expansion).
func SolveBentoLayout(spec BentoSpec, availWidth float32) BentoLayoutResult {
	if availWidth < 1 {
		availWidth = bentoDefaultCardWidth
	}
	gap := spec.Gap
	if gap < 0 {
		gap = 0
	} else if gap == 0 && spec.Gap == 0 {
		gap = bentoDefaultGap
	}
	rowH := spec.RowHeight
	if rowH <= 0 {
		rowH = bentoDefaultRowHeight
	}

	tier := bentoTierForWidth(availWidth)
	cols := tier.Cols()
	if spec.MaxCols > 0 && cols > spec.MaxCols {
		cols = spec.MaxCols
	}
	if cols < 1 {
		cols = 1
	}

	res := BentoLayoutResult{
		Tier:         tier,
		Cols:         cols,
		Width:        availWidth,
		Gap:          gap,
		RowHeight:    rowH,
		MaxTileWidth: spec.MaxTileWidth,
	}
	if len(spec.Tiles) == 0 {
		return res
	}

	// Apply per-tier TileCollapse rules (hide / demote).
	var activeTiles []BentoTile
	var demotedTiles []BentoTile
	for _, t := range spec.Tiles {
		switch t.Collapse[tier] {
		case CollapseHide:
			continue
		case CollapseDemote:
			demotedTiles = append(demotedTiles, t)
		default:
			activeTiles = append(activeTiles, t)
		}
	}
	if len(activeTiles) == 0 && len(demotedTiles) == 0 {
		return res
	}

	// Mode A: Named grid-template-areas for the active tier.
	if spec.Areas != nil {
		if tpl, ok := spec.Areas[tier]; ok && len(tpl) > 0 {
			if areas, areaCols, areaRows, err := ParseBentoAreas(tpl); err == nil && areaCols > 0 {
				res.UsedAreas = true
				res.Cols = areaCols
				var placed []BentoPlacement
				var leftover []BentoTile

				for _, t := range activeTiles {
					if ar, found := areas[t.ID]; found {
						placed = append(placed, BentoPlacement{
							ID:      t.ID,
							Col:     ar.Col,
							Row:     ar.Row,
							ColSpan: ar.ColSpan,
							RowSpan: ar.RowSpan,
							Tier:    tier,
							Cols:    areaCols,
						})
					} else {
						leftover = append(leftover, t)
					}
				}
				leftover = append(leftover, demotedTiles...)

				totalRows := areaRows
				if len(placed) == 0 {
					totalRows = 0
				}
				if len(leftover) > 0 {
					extra, extraRows := solveBentoBinPack(leftover, areaCols, tier, !spec.NoStretchTrailing)
					for i := range extra {
						extra[i].Row += totalRows
					}
					placed = append(placed, extra...)
					totalRows += extraRows
				}

				res.Rows = totalRows
				res.Placements = finalizeBentoPixels(placed, areaCols, availWidth, gap, rowH, spec.MaxTileWidth)
				if totalRows > 0 {
					res.Height = float32(totalRows)*rowH + float32(totalRows-1)*gap
				}
				return res
			}
		}
	}

	// Mode B: Automatic Greedy Bento Bin-Packing (normal tiles first, demoted after).
	ordered := append(activeTiles, demotedTiles...)
	placed, totalRows := solveBentoBinPack(ordered, cols, tier, !spec.NoStretchTrailing)
	res.Rows = totalRows
	res.Placements = finalizeBentoPixels(placed, cols, availWidth, gap, rowH, spec.MaxTileWidth)
	if totalRows > 0 {
		res.Height = float32(totalRows)*rowH + float32(totalRows-1)*gap
	}
	return res
}

func solveBentoBinPack(tiles []BentoTile, cols int, tier BentoTier, stretchTrailing bool) ([]BentoPlacement, int) {
	if cols < 1 {
		cols = 1
	}
	var occ [][]bool
	ensureRows := func(n int) {
		for len(occ) < n {
			occ = append(occ, make([]bool, cols))
		}
	}
	canFit := func(r, c, cSpan, rSpan int) bool {
		if c < 0 || c+cSpan > cols {
			return false
		}
		ensureRows(r + rSpan)
		for rr := r; rr < r+rSpan; rr++ {
			for cc := c; cc < c+cSpan; cc++ {
				if occ[rr][cc] {
					return false
				}
			}
		}
		return true
	}
	occupy := func(r, c, cSpan, rSpan int) {
		ensureRows(r + rSpan)
		for rr := r; rr < r+rSpan; rr++ {
			for cc := c; cc < c+cSpan; cc++ {
				occ[rr][cc] = true
			}
		}
	}

	placements := make([]BentoPlacement, 0, len(tiles))
	maxRow := 0

	for _, t := range tiles {
		minC := clamp(t.MinCols, 1, cols)
		prefC := t.PrefCols
		if prefC <= 0 {
			prefC = 1
		}
		prefC = clamp(prefC, minC, cols)
		rSpan := t.RowSpan
		if rSpan <= 0 {
			rSpan = 1
		}

		placed := false
		for r := 0; !placed; r++ {
			ensureRows(r + rSpan)
			// Prefer exact prefC; if row already has content and a smaller span >= minC fits cleanly, try shrinking down to minC.
			for span := prefC; span >= minC && !placed; span-- {
				for c := 0; c <= cols-span; c++ {
					if canFit(r, c, span, rSpan) {
						occupy(r, c, span, rSpan)
						placements = append(placements, BentoPlacement{
							ID:      t.ID,
							Col:     c,
							Row:     r,
							ColSpan: span,
							RowSpan: rSpan,
							Tier:    tier,
							Cols:    cols,
						})
						if r+rSpan > maxRow {
							maxRow = r + rSpan
						}
						placed = true
						break
					}
				}
			}
		}
	}

	// Orphan-gap cleanup: stretch trailing single-row tiles cleanly to eliminate ragged empty slots.
	if stretchTrailing && cols > 1 {
		// Pass 1: Pure single-row bands with trailing empty columns distribute extra columns evenly.
		for r := 0; r < maxRow; r++ {
			var idxs []int
			pureSingleRow := true
			usedCols := 0
			for i, p := range placements {
				if p.Row <= r && r < p.Row+p.RowSpan {
					if p.RowSpan > 1 {
						pureSingleRow = false
						break
					}
					idxs = append(idxs, i)
					usedCols += p.ColSpan
				}
			}
			if !pureSingleRow || len(idxs) == 0 || usedCols >= cols {
				continue
			}
			sort.Slice(idxs, func(a, b int) bool {
				return placements[idxs[a]].Col < placements[idxs[b]].Col
			})
			extra := cols - usedCols
			for k := 0; k < extra; k++ {
				placements[idxs[k%len(idxs)]].ColSpan++
			}
			curCol := 0
			for _, idx := range idxs {
				placements[idx].Col = curCol
				curCol += placements[idx].ColSpan
			}
			for c := 0; c < cols; c++ {
				occ[r][c] = true
			}
		}

		// Pass 2: In rows sharing space with multi-row tiles, extend any single-row tile
		// into contiguous empty cells directly to its right.
		for i := range placements {
			p := &placements[i]
			if p.RowSpan != 1 {
				continue
			}
			for p.Col+p.ColSpan < cols && !occ[p.Row][p.Col+p.ColSpan] {
				occ[p.Row][p.Col+p.ColSpan] = true
				p.ColSpan++
			}
		}
	}

	return placements, maxRow
}

func finalizeBentoPixels(placements []BentoPlacement, cols int, availWidth, gap, rowH, maxTileW float32) []BentoPlacement {
	if cols < 1 {
		cols = 1
	}
	colW := (availWidth - gap*float32(cols-1)) / float32(cols)
	if maxTileW > 0 && colW > maxTileW {
		colW = maxTileW
	}
	if colW < 1 {
		colW = 1
	}
	out := make([]BentoPlacement, len(placements))
	for i, p := range placements {
		p.Cols = cols
		p.X = float32(p.Col) * (colW + gap)
		p.W = float32(p.ColSpan)*colW + float32(p.ColSpan-1)*gap
		p.Y = float32(p.Row) * (rowH + gap)
		p.H = float32(p.RowSpan)*rowH + float32(p.RowSpan-1)*gap
		out[i] = p
	}
	return out
}

// ==================== UNIFIED MYGO BENTO RENDERER ====================

// renderBentoGrid renders one declarative BentoSpec across BOTH Board and
// Floating Card hosts, smoothly reflowing as container width crosses
// breakpoints (<480 / 480–767 / 768–1023 / >=1024).
//
//   - When spec.RowHeight > 0: renders an absolute-positioned 2D Bento canvas
//     with spring Position+Size transitions on every tile.
//   - When spec.RowHeight <= 0: renders an auto-height responsive flow via
//     recursive guillotine band/track decomposition so variable-height lists,
//     cards, and multi-row Bento areas never clip or overflow horizontally.
func (s *Shell) renderBentoGrid(key string, spec BentoSpec) {
	if len(spec.Tiles) == 0 {
		return
	}
	tileMap := make(map[string]BentoTile, len(spec.Tiles))
	for _, t := range spec.Tiles {
		tileMap[t.ID] = t
	}

	container := ui.Box().Key(key).Style(style.Width(style.Fill), style.Position(style.Relative))
	boxSize := container.Size()
	container.Children(func() {
		lookDynamic(func() {
			tierW := spec.Width
			if tierW <= 0 {
				tierW = s.currentSurfaceWidth()
			}
			pixelW := spec.Width
			if pixelW <= 0 {
				if measured := boxSize.Get().Width; measured > 0 {
					pixelW = measured
				} else {
					pixelW = tierW
				}
			}

			// Solve tracks against tierW (viewport/surface breakpoints) and compute
			// pixel geometry against pixelW (exact container inner width).
			res := SolveBentoLayout(spec, tierW)
			if pixelW != tierW {
				res.Width = pixelW
				res.Placements = finalizeBentoPixels(res.Placements, res.Cols, pixelW, res.Gap, res.RowHeight, spec.MaxTileWidth)
			}

			if spec.RowHeight > 0 {
				renderBentoCanvas(key, res, tileMap)
				return
			}
			renderBentoFlow(key, res, tileMap)
		})
	})
}

func bentoTileTransition() style.Attr {
	return ui.Animate(&ui.Transition{
		Position:  true,
		Size:      true,
		Animation: curve(curveSpring, 380),
	})
}

func renderBentoCanvas(key string, res BentoLayoutResult, tileMap map[string]BentoTile) {
	ui.Box().Key(key + "-canvas").Style(
		style.Width(style.Fill),
		style.Height(res.Height),
		style.Position(style.Relative),
	).Children(func() {
		for _, p := range res.Placements {
			p := p
			tile := tileMap[p.ID]
			ui.Box().Key(key + "-tile-" + p.ID).Style(
				style.Position(style.Absolute),
				style.Left(p.X), style.Top(p.Y),
				style.Width(p.W), style.Height(p.H),
				bentoTileTransition(),
			).Children(func() {
				if tile.Render != nil {
					tile.Render(p)
				}
			})
		}
	})
}

func renderBentoFlow(key string, res BentoLayoutResult, tileMap map[string]BentoTile) {
	if len(res.Placements) == 0 {
		return
	}
	renderBentoRegion(key, res.Placements, 0, res.Rows, 0, res.Cols, res.Gap, res.RowHeight, res.Width, res.MaxTileWidth, tileMap, 0)
}

func bentoSpanMaxWidth(spanCols int, maxTileW, gap float32) float32 {
	if maxTileW <= 0 || spanCols <= 0 {
		return 0
	}
	return float32(spanCols)*maxTileW + float32(spanCols-1)*gap
}

// renderBentoRegion recursively decomposes a 2D placement rectangle into
// horizontal row bands and vertical column tracks so both single-row strips and
// multi-row Bento grids flow at natural auto-height with exact track ratios.
func renderBentoRegion(
	key string,
	ps []BentoPlacement,
	r0, r1, c0, c1 int,
	gap, rowH, availW, maxTileW float32,
	tileMap map[string]BentoTile,
	depth int,
) {
	if len(ps) == 0 {
		return
	}
	if len(ps) == 1 && ps[0].Row == r0 && ps[0].RowSpan == r1-r0 && ps[0].Col == c0 && ps[0].ColSpan == c1-c0 {
		p := ps[0]
		tile := tileMap[p.ID]
		tileSt := style.Of(
			style.Width(style.Fill), style.MinWidth(0),
			bentoTileTransition(),
		)
		if mw := bentoSpanMaxWidth(p.ColSpan, maxTileW, gap); mw > 0 {
			tileSt = style.Of(tileSt, style.MaxWidth(mw))
		}
		ui.Column().Key(key + "-tile-" + p.ID).Style(tileSt).Children(func() {
			if tile.Render != nil {
				tile.Render(p)
			}
		})
		return
	}

	// 1. Try horizontal cuts (row boundaries r in (r0, r1) that no tile spans across).
	var hCuts []int
	for r := r0 + 1; r < r1; r++ {
		clear := true
		for _, p := range ps {
			if p.Row < r && p.Row+p.RowSpan > r {
				clear = false
				break
			}
		}
		if clear {
			hCuts = append(hCuts, r)
		}
	}
	if len(hCuts) > 0 {
		ui.Column().Key(fmt.Sprintf("%s-col-%d-%d-%d", key, depth, r0, c0)).Style(
			style.Width(style.Fill), style.MinWidth(0), style.Gap(gap),
		).Children(func() {
			prevR := r0
			bounds := append(hCuts, r1)
			for _, nextR := range bounds {
				var sub []BentoPlacement
				for _, p := range ps {
					if p.Row >= prevR && p.Row+p.RowSpan <= nextR {
						sub = append(sub, p)
					}
				}
				if len(sub) > 0 {
					renderBentoRegion(key, sub, prevR, nextR, c0, c1, gap, rowH, availW, maxTileW, tileMap, depth+1)
				}
				prevR = nextR
			}
		})
		return
	}

	// 2. Try vertical cuts (column boundaries c in (c0, c1) that no tile spans across).
	var vCuts []int
	for c := c0 + 1; c < c1; c++ {
		clear := true
		for _, p := range ps {
			if p.Col < c && p.Col+p.ColSpan > c {
				clear = false
				break
			}
		}
		if clear {
			vCuts = append(vCuts, c)
		}
	}
	if len(vCuts) > 0 {
		rowSt := style.Of(style.Width(style.Fill), style.MinWidth(0), style.Gap(gap), style.Align(style.Stretch))
		if mw := bentoSpanMaxWidth(c1-c0, maxTileW, gap); mw > 0 {
			rowSt = style.Of(rowSt, style.MaxWidth(mw))
		}
		ui.Row().Key(fmt.Sprintf("%s-row-%d-%d-%d", key, depth, r0, c0)).Style(rowSt).Children(func() {
			prevC := c0
			bounds := append(vCuts, c1)
			for _, nextC := range bounds {
				var sub []BentoPlacement
				for _, p := range ps {
					if p.Col >= prevC && p.Col+p.ColSpan <= nextC {
						sub = append(sub, p)
					}
				}
				spanCols := nextC - prevC
				if len(sub) == 0 {
					// Explicit empty track keeps exact column proportions.
					spSt := style.Of(style.Grow(float32(spanCols)), style.Basis(0), style.MinWidth(0))
					if mw := bentoSpanMaxWidth(spanCols, maxTileW, gap); mw > 0 {
						spSt = style.Of(spSt, style.MaxWidth(mw))
					}
					ui.Box().Key(fmt.Sprintf("%s-sp-%d-%d-%d", key, depth, r0, prevC)).Style(spSt)
				} else if len(sub) == 1 {
					p := sub[0]
					tile := tileMap[p.ID]
					tileSt := style.Of(
						style.Grow(float32(spanCols)), style.Basis(0), style.MinWidth(0), style.Height(style.Fill),
						bentoTileTransition(),
					)
					if mw := bentoSpanMaxWidth(spanCols, maxTileW, gap); mw > 0 {
						tileSt = style.Of(tileSt, style.MaxWidth(mw))
					}
					ui.Column().Key(key + "-tile-" + p.ID).Style(tileSt).Children(func() {
						if tile.Render != nil {
							prev := inBentoStretchedCell
							inBentoStretchedCell = true
							defer func() { inBentoStretchedCell = prev }()
							tile.Render(p)
						}
					})
				} else {
					trkSt := style.Of(style.Grow(float32(spanCols)), style.Basis(0), style.MinWidth(0), style.Gap(gap))
					if mw := bentoSpanMaxWidth(spanCols, maxTileW, gap); mw > 0 {
						trkSt = style.Of(trkSt, style.MaxWidth(mw))
					}
					ui.Column().Key(fmt.Sprintf("%s-trk-%d-%d-%d", key, depth, r0, prevC)).Style(trkSt).Children(func() {
						renderBentoRegion(key, sub, r0, r1, prevC, nextC, gap, rowH, availW, maxTileW, tileMap, depth+1)
					})
				}
				prevC = nextC
			}
		})
		return
	}

	// 3. Fallback for non-guillotine pinwheel topologies: absolute positioned canvas.
	subRows := r1 - r0
	subCols := c1 - c0
	if subRows < 1 {
		subRows = 1
	}
	if subCols < 1 {
		subCols = 1
	}
	rel := make([]BentoPlacement, len(ps))
	for i, p := range ps {
		p.Row -= r0
		p.Col -= c0
		rel[i] = p
	}
	subRes := BentoLayoutResult{
		Cols:         subCols,
		Rows:         subRows,
		Width:        availW,
		Height:       float32(subRows)*rowH + float32(subRows-1)*gap,
		Gap:          gap,
		RowHeight:    rowH,
		MaxTileWidth: maxTileW,
		Placements:   finalizeBentoPixels(rel, subCols, availW, gap, rowH, maxTileW),
	}
	renderBentoCanvas(fmt.Sprintf("%s-fb-%d", key, depth), subRes, tileMap)
}

// ==================== SHARED QUIET M3E BENTO TILE HELPER ====================

// bentoMetricTile renders an adaptive KPI / summary tile that stretches cleanly
// inside any BentoPlacement cell (active state uses Accent.Primary value color
// plus a 3px underline bar rather than a loud box border).
func (s *Shell) bentoMetricTile(key, label, value, meta string, active bool, onClick func()) {
	lk := curLook()
	valCol := theme.Ink
	if active {
		valCol = lk.Accent.Primary
	}
	st := style.Of(
		style.Width(style.Fill), style.Grow(1), style.MinWidth(0),
		style.Padding(14, 16), style.Radius(lk.ROuter), style.Gap(3),
		style.Background(lk.Tile), style.BorderWidth(lk.TileBorderW), style.BorderColor(lk.TileBorder),
	)
	if onClick != nil {
		st = style.Of(st, style.Hover(style.Background(lk.RowHover.Over(lk.Tile))), style.Cursor(style.CursorPointer))
	}
	col := ui.Column().Key(key).Style(st)
	if onClick != nil {
		col = col.Role(ui.RoleButton).Label(label)
	}
	col.Children(func() {
		ui.Text(label).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true))
		ui.Text(value).Style(style.Font(theme.Display), style.FontSize(lk.Type.Title+4), style.FontWeight(600), style.LetterSpacing(-0.4), style.TextColor(valCol), style.SingleLine(true))
		if meta != "" {
			ui.Text(meta).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.SingleLine(true))
		}
		if active {
			ui.Box().Key(key + "-bar").Style(
				style.Margin(4, 0, 0, 0), style.Width(24), style.Height(3), style.Radius(1.5),
				style.Background(lk.Accent.Primary),
			)
		}
	})
	if onClick != nil {
		col.OnClick(onClick)
	}
}
