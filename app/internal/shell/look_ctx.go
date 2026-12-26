package shell

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// ==================== ADAPTIVE LOOK CONTEXT STACK ====================
//
// MyGo builds view trees synchronously on the main UI thread. We maintain a
// lightweight look stack carrying the resolved theme.Look (plus its source
// LookCtx so skin switches inside ui.Dynamic always re-resolve cleanly) and
// the current container nesting depth for the One-Container Rule.

type lookFrame struct {
	ctx    theme.LookCtx
	hasCtx bool
	look   theme.Look
	skin   string
	depth  int
}

var lookStack []lookFrame

// defaultLook returns the fallback Calm Board / Slate look for the live skin.
func defaultLook() theme.Look {
	return theme.Resolve(theme.LookCtx{
		Host: theme.HostBoard,
		Seed: theme.SeedSlate,
		Skin: theme.Skin(),
	})
}

// curLook returns the active theme.Look for the current render scope.
// If the global skin changed since the frame was pushed (e.g. inside a Dynamic
// callback after a theme toggle), it re-resolves on the fly without mutating state.
func curLook() theme.Look {
	if len(lookStack) == 0 {
		return defaultLook()
	}
	top := lookStack[len(lookStack)-1]
	liveSkin := theme.Skin()
	if top.skin != liveSkin {
		if top.hasCtx {
			c := top.ctx
			c.Skin = liveSkin
			return theme.Resolve(c)
		}
		return theme.Resolve(theme.LookCtx{
			Host: top.look.Host,
			Seed: top.look.Identity.Name,
			Skin: liveSkin,
		})
	}
	return top.look
}

// curContainerDepth returns the active card-nesting depth (0 = top-level tile,
// >= 1 = inside an existing tile and therefore subject to the One-Container Rule).
func curContainerDepth() int {
	if len(lookStack) == 0 {
		return 0
	}
	return lookStack[len(lookStack)-1].depth
}

// withLook pushes lk onto the look stack (preserving container depth) for fn.
func withLook(lk theme.Look, fn func()) {
	withLookDepth(lk, curContainerDepth(), fn)
}

// withLookDepth pushes lk with an explicit container depth for fn.
func withLookDepth(lk theme.Look, depth int, fn func()) {
	lookStack = append(lookStack, lookFrame{
		look:  lk,
		skin:  theme.Skin(),
		depth: depth,
	})
	defer func() {
		lookStack = lookStack[:len(lookStack)-1]
	}()
	fn()
}

// withLookCtx resolves c (using live theme.Skin() when c.Skin is empty) and
// pushes it with depth for fn. Capturing LookCtx lets lookDynamic re-resolve
// cleanly whenever skin changes.
func withLookCtx(c theme.LookCtx, depth int, fn func()) {
	liveSkin := c.Skin
	if liveSkin == "" {
		liveSkin = theme.Skin()
	}
	resolved := theme.Resolve(theme.LookCtx{
		Host:  c.Host,
		Width: c.Width,
		Seed:  c.Seed,
		Skin:  liveSkin,
	})
	lookStack = append(lookStack, lookFrame{
		ctx:    c,
		hasCtx: true,
		look:   resolved,
		skin:   liveSkin,
		depth:  depth,
	})
	defer func() {
		lookStack = lookStack[:len(lookStack)-1]
	}()
	fn()
}

// withContainerDepth runs fn with the container nesting depth shifted by delta.
func withContainerDepth(delta int, fn func()) {
	d := curContainerDepth() + delta
	if d < 0 {
		d = 0
	}
	if len(lookStack) == 0 {
		withLookDepth(defaultLook(), d, fn)
		return
	}
	top := lookStack[len(lookStack)-1]
	top.depth = d
	lookStack = append(lookStack, top)
	defer func() {
		lookStack = lookStack[:len(lookStack)-1]
	}()
	fn()
}

// lookDynamic wraps ui.Dynamic so asynchronous re-renders preserve the enclosing
// Look and container depth (and re-resolve skin tokens if the user toggled skins).
func lookDynamic(fn func()) {
	hasFrame := len(lookStack) > 0
	var captured lookFrame
	if hasFrame {
		captured = lookStack[len(lookStack)-1]
	}
	if inSettingsKit() { // a later re-render keeps the Settings kit on
		inner := fn
		fn = func() { withSettingsKit(inner) }
	}
	ui.Dynamic(func() {
		if !hasFrame {
			fn()
			return
		}
		if captured.hasCtx {
			c := captured.ctx
			c.Skin = theme.Skin()
			withLookCtx(c, captured.depth, fn)
			return
		}
		lk := captured.look
		if captured.skin != theme.Skin() {
			lk = theme.Resolve(theme.LookCtx{
				Host: lk.Host,
				Seed: lk.Identity.Name,
				Skin: theme.Skin(),
			})
		}
		withLookDepth(lk, captured.depth, fn)
	})
}

// ==================== CANONICAL VIEW SEED & SHELL RESOLVER ====================

// consoleViewSeed returns the canonical theme Seed ID for a Board view constant.
// Board page title dots, hub popover dots, and torn-out card headers/content all
// share this single source of truth so surfaces stay visually unified across modes.
func consoleViewSeed(view string) string {
	switch view {
	case cViewChat, cViewSettings, cViewProjects, cViewProjectDetail:
		return theme.SeedSlate
	case cViewAutomations, cViewTasks, cViewFeed:
		return theme.SeedIris
	case cViewCalendar, cViewOverview, cViewBuiltinApp:
		return theme.SeedTeal
	case cViewIdeas:
		return theme.SeedOchre
	case cViewResources, cViewFiles:
		return theme.SeedRose
	case cViewInbox, cViewAttention:
		return theme.SeedTerracotta
	case cViewExtensions, cViewHooks, cViewSkills:
		return theme.SeedMoss
	case cViewModulePage:
		return theme.SeedIris
	default:
		return theme.SeedSlate
	}
}

// currentConsoleViewSeed resolves the active Board view's canonical seed,
// honoring per-project domain seeds, built-in app seeds, and module seeds.
func (s *Shell) currentConsoleViewSeed() string {
	if s == nil {
		return theme.SeedSlate
	}
	switch s.console.view {
	case cViewProjectDetail:
		if s.mem != nil && s.console.activeProjectID != "" {
			if p, err := s.mem.GetProject(s.console.activeProjectID); err == nil {
				_, _, seed := s.resolveProjectIdentity(p)
				if seed != "" {
					return seed
				}
			}
		}
		return theme.SeedSlate
	case cViewBuiltinApp:
		if id := strings.TrimSpace(s.console.activeBuiltinAppID); id != "" {
			return theme.CanonicalSeed(id)
		}
		return theme.SeedTeal
	case cViewModulePage:
		if modID := strings.TrimSpace(s.console.activeModuleID); modID != "" {
			if mod, ok := s.moduleRegistry().Lookup(modID); ok {
				return s.moduleSeed(mod)
			}
		}
		return theme.SeedIris
	default:
		return consoleViewSeed(s.console.view)
	}
}

// moduleSeed returns a developer Module's canonical seed (defaults to SeedIris).
func (s *Shell) moduleSeed(mod AgentLiteModule) string {
	if strings.TrimSpace(mod.Seed) != "" {
		return theme.CanonicalSeed(mod.Seed)
	}
	return theme.SeedIris
}

// resolveProjectIdentity resolves a project's canonical monogram glyph, category
// label, and theme Seed across both built-in domain modules and developer Modules.
func (s *Shell) resolveProjectIdentity(p memory.ProjectMeta) (glyph, label, seed string) {
	dm := viewsExt(s).projectDomain(p)
	glyph = dm.Glyph
	label = dm.Badge
	if dm.ID != "general" && dm.Name != "" {
		label = dm.Name
	}
	seed = dm.Seed
	if dm.ID == "general" && strings.TrimSpace(p.Kind) != "" {
		reg := s.moduleRegistry()
		reg.mu.RLock()
		for _, id := range reg.order {
			m := reg.modules[id]
			if m == nil || !m.Enabled {
				continue
			}
			for _, mc := range m.Categories {
				if mc.ID == p.Kind {
					if rs := []rune(strings.TrimSpace(mc.Label)); len(rs) > 0 {
						glyph = string(rs[0])
					}
					label = mc.Label
					seed = s.moduleSeed(*m)
					reg.mu.RUnlock()
					return glyph, label, seed
				}
			}
		}
		reg.mu.RUnlock()
	}
	return glyph, label, seed
}

// resolveLookCtx maps a shell SurfaceHost + seed into a theme.LookCtx using the
// live container width and skin.
func (s *Shell) resolveLookCtx(host SurfaceHost, seed string) theme.LookCtx {
	w := float32(0)
	if s != nil {
		w = s.currentSurfaceWidth()
	}
	h := theme.HostBoard
	if host == HostFloatingCard {
		h = theme.HostCard
	} else if w > 0 && w < 480 {
		h = theme.HostBoardSlot
	}
	if strings.TrimSpace(seed) == "" {
		seed = theme.SeedSlate
	}
	return theme.LookCtx{
		Host:  h,
		Width: w,
		Seed:  seed,
		Skin:  theme.Skin(),
	}
}

// resolveLook resolves the active theme.Look for a shell SurfaceHost and seed.
func (s *Shell) resolveLook(host SurfaceHost, seed string) theme.Look {
	return theme.Resolve(s.resolveLookCtx(host, seed))
}

// ==================== ONE-CONTAINER RULE HELPER ====================

// tileChrome computes the visual chrome for a card/section at nesting depth.
// Depth 0 renders as a full Tile matching lk; depth >= 1 flattens into a
// borderless, transparent section (caller draws a top 1px lk.Divider).
func tileChrome(lk theme.Look, depth int) (bg style.Color, borderW float32, borderC style.Color, radius, padV, padH float32, flat bool) {
	if depth >= 1 {
		return style.Transparent, 0, style.Transparent, 0, 12, 0, true
	}
	if inSettingsKit() { // Alma sgCard: radius 12, 1px border, padding 12×14
		return theme.SurfaceLowest, sgRule, theme.Line, sgRadius, sgCardPadY, sgCardPadX, false
	}
	return lk.Tile, lk.TileBorderW, lk.TileBorder, lk.ROuter, lk.PadTileV, lk.PadTileH, false
}

// ==================== ADAPTIVE CONSOLE PRIMITIVES ====================

// metricItem describes a single KPI cell for consoleMetrics.
type metricItem struct {
	Label   string
	Value   string
	Meta    string
	Active  bool
	OnClick func()
}

// consoleMetrics renders a group of KPIs according to curLook().Metric:
//   - MetricHidden (<340px): renders nothing.
//   - MetricPills (Card / Lite / Compact): compact wrapping pill badges.
//   - MetricStrip (Board / Expanded / Wide): ONE unified tile with inline cells
//     separated by 1px vertical dividers; active cell uses Accent.Primary value
//     color + 3px bottom bar (no heavy box border).
func (s *Shell) consoleMetrics(key string, items []metricItem) {
	if len(items) == 0 {
		return
	}
	lk := curLook()
	switch lk.Metric {
	case theme.MetricHidden:
		return

	case theme.MetricPills:
		ui.Row().Key(key).Style(style.Width(style.Fill), style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
			for i, it := range items {
				it := it
				bg := lk.TonalBg
				valFg := theme.Ink
				lblFg := theme.Ink3
				if it.Active {
					bg = lk.SelBg
					valFg = lk.Accent.Primary
					if lk.E >= 0.5 {
						lblFg = lk.SelFg
					}
				}
				st := style.Of(
					style.Padding(4, 10), style.Radius(999), style.Gap(5),
					style.Align(style.Center), style.Background(bg), style.NoShrink(true),
				)
				if lk.E < 0.5 && it.Active {
					st = style.Of(st, style.BorderWidth(1), style.BorderColor(lk.Accent.Primary.Alpha(0.35)))
				}
				if it.OnClick != nil {
					st = style.Of(st, style.Cursor(style.CursorPointer), style.Hover(style.Background(lk.RowHover.Over(bg))))
				}
				pill := ui.Row().Key(fmt.Sprintf("%s-p-%d", key, i)).Style(st)
				if it.OnClick != nil {
					pill = pill.Role(ui.RoleButton).Label(it.Label)
				}
				pill.Children(func() {
					ui.Text(it.Label).Style(style.FontSize(lk.Type.Caption), style.FontWeight(500), style.TextColor(lblFg), style.SingleLine(true))
					ui.Text(it.Value).Style(style.Font(theme.Display), style.FontSize(lk.Type.Meta), style.FontWeight(600), style.TextColor(valFg), style.SingleLine(true))
				})
				if it.OnClick != nil {
					pill.OnClick(it.OnClick)
				}
			}
		})

	default: // MetricStrip
		bg, borderW, borderC, radius, _, _, flat := tileChrome(lk, curContainerDepth())
		stripSt := style.Of(
			style.Width(style.Fill), style.Align(style.Stretch), style.Gap(0),
			style.Padding(12, 4), style.Radius(radius),
			style.Background(bg), style.BorderWidth(borderW), style.BorderColor(borderC),
		)
		if flat {
			stripSt = style.Of(
				style.Width(style.Fill), style.Align(style.Stretch), style.Gap(0),
				style.Padding(10, 0), style.Background(style.Transparent),
			)
		}
		ui.Row().Key(key).Style(stripSt).Children(func() {
			for i, it := range items {
				it := it
				if i > 0 {
					ui.Box().Key(fmt.Sprintf("%s-div-%d", key, i)).Style(
						style.Width(1), style.Margin(4, 0), style.Background(lk.Divider), style.NoShrink(true),
					)
				}
				valFg := theme.Ink
				if it.Active {
					valFg = lk.Accent.Primary
				}
				cellSt := style.Of(
					style.Grow(1), style.Basis(0), style.MinWidth(0),
					style.Padding(4, 16), style.Gap(3), style.Radius(lk.RInner),
				)
				if it.OnClick != nil {
					cellSt = style.Of(cellSt, style.Cursor(style.CursorPointer), style.Hover(style.Background(lk.RowHover)))
				}
				cell := ui.Column().Key(fmt.Sprintf("%s-c-%d", key, i)).Style(cellSt)
				if it.OnClick != nil {
					cell = cell.Role(ui.RoleButton).Label(it.Label)
				}
				cell.Children(func() {
					ui.Text(it.Label).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true))
					ui.Text(it.Value).Style(
						style.Font(theme.Display), style.FontSize(lk.Type.Title+4), style.FontWeight(600),
						style.LetterSpacing(-0.4), style.TextColor(valFg), style.SingleLine(true),
					)
					if it.Meta != "" {
						ui.Text(it.Meta).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.SingleLine(true))
					}
					if it.Active {
						ui.Box().Key(fmt.Sprintf("%s-bar-%d", key, i)).Style(
							style.Margin(4, 0, 0, 0), style.Width(24), style.Height(3), style.Radius(1.5),
							style.Background(lk.Accent.Primary),
						)
					}
				})
				if it.OnClick != nil {
					cell.OnClick(it.OnClick)
				}
			}
		})
	}
}

// consoleRow renders a flat, transparent list row with hover state matching lk.
func (s *Shell) consoleRow(key string, onClick func(), body func()) ui.Element {
	lk := curLook()
	padV, padH := float32(10), float32(4)
	if lk.E >= 0.5 || lk.Density == theme.DensityCompact {
		padV, padH = 9, 2
	}
	st := style.Of(
		style.Width(style.Fill), style.Padding(padV, padH), style.Gap(10),
		style.Align(style.Center), style.Radius(lk.RInner),
		style.Background(style.Transparent),
		style.Hover(style.Background(lk.RowHover)),
	)
	if onClick != nil {
		st = style.Of(st, style.Cursor(style.CursorPointer))
	}
	row := ui.Row().Key(key).Style(st)
	row.Children(body)
	if onClick != nil {
		row.OnClick(onClick)
	}
	return row
}

// consoleList renders n rows separated by 1px lk.Divider lines (no nested boxes).
func (s *Shell) consoleList(key string, n int, renderRow func(i int)) {
	lk := curLook()
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
		for i := 0; i < n; i++ {
			if i > 0 {
				ui.Box().Key(fmt.Sprintf("%s-sep-%d", key, i)).Style(
					style.Height(1), style.Width(style.Fill), style.Background(lk.Divider),
				)
			}
			renderRow(i)
		}
	})
}

// consoleSegmented renders an adaptive segmented control:
// Track pill (lk.Track, radius 999, padding 3) + active thumb (lk.SelBg/lk.SelFg
// weight 600; subtle elevation shadow in calm mode).
func (s *Shell) consoleSegmented(key string, opts []string, active int, onSelect func(int)) {
	s.consoleSegmentedLabeled(key, opts, nil, active, onSelect)
}

// consoleSegmentedLabeled renders consoleSegmented with optional distinct
// accessibility labels per option (falling back to opts[i] when empty).
func (s *Shell) consoleSegmentedLabeled(key string, opts, labels []string, active int, onSelect func(int)) {
	lk := curLook()
	trackR, itemR := float32(999), float32(999)
	itemPad := style.Padding(5, 13)
	if inSettingsKit() { // Alma tab strip: radius 7 track, radius 6 tabs
		trackR, itemR = sgTabsRadius, sgTabRadius
		itemPad = style.Padding(4.5, 11)
	}
	ui.Row().Key(key).Style(
		style.Padding(3), style.Gap(2), style.Radius(trackR),
		style.Background(lk.Track), style.Align(style.Center), style.NoShrink(true),
	).Role(ui.RoleTabList).Children(func() {
		for i, lbl := range opts {
			i, lbl := i, lbl
			a11y := lbl
			if labels != nil && i < len(labels) && labels[i] != "" {
				a11y = labels[i]
			}
			isAct := i == active
			fg, fw := theme.Ink2, style.Weight(500)
			st := style.Of(
				itemPad, style.Radius(itemR), style.Cursor(style.CursorPointer), style.NoShrink(true),
			)
			if isAct && inSettingsKit() {
				fg = theme.Ink
				st = style.Of(st, style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line))
			} else if isAct {
				fg, fw = lk.SelFg, style.Weight(600)
				st = style.Of(st, style.Background(lk.SelBg))
			} else {
				st = style.Of(st, style.Background(style.Transparent), style.Hover(style.Background(lk.RowHover)))
			}
			item := ui.Box().Key(fmt.Sprintf("%s-%d", key, i)).Style(st).Role(ui.RoleButton).Label(a11y).Children(func() {
				ui.Text(lbl).Style(style.FontSize(lk.Type.Meta), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
			})
			if !isAct && onSelect != nil {
				item.OnClick(func() { onSelect(i) })
			}
		}
	})
}

// consoleFilterChips renders a compact horizontal group of filter chips.
// Calm selected uses SurfaceHigh/Ink; expressive selected uses lk.SelBg/lk.SelFg.
func (s *Shell) consoleFilterChips(key string, opts []string, active int, onSelect func(int)) {
	lk := curLook()
	ui.Row().Key(key).Style(style.Gap(4), style.Wrap(true), style.Align(style.Center)).Children(func() {
		for i, lbl := range opts {
			i, lbl := i, lbl
			isAct := i == active
			bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
			if isAct {
				fw = style.Weight(600)
				if lk.E < 0.5 {
					bg, fg = theme.SurfaceHigh, theme.Ink
				} else {
					bg, fg = lk.SelBg, lk.SelFg
				}
			}
			hoverBg := lk.RowHover
			if isAct {
				hoverBg = bg
			}
			chipR := float32(999)
			if inSettingsKit() {
				chipR = mgBtnRadius
			}
			chip := ui.Box().Key(fmt.Sprintf("%s-%d", key, i)).Style(
				style.Padding(4, 10), style.Radius(chipR), style.Background(bg),
				style.Hover(style.Background(hoverBg)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(lbl).Children(func() {
				ui.Text(lbl).Style(style.FontSize(lk.Type.Meta), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
			})
			if !isAct && onSelect != nil {
				chip.OnClick(func() { onSelect(i) })
			}
		}
	})
}

// consoleSectionHeader renders a section title row at lk.Type.Heading (weight 600)
// with an optional muted count (>= 0) and right-aligned action slot.
func (s *Shell) consoleSectionHeader(title string, count int, right func()) {
	lk := curLook()
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
		ui.Text(title).Style(
			style.FontSize(lk.Type.Heading), style.FontWeight(600),
			style.TextColor(theme.Ink), style.SingleLine(true),
		)
		if count >= 0 {
			ui.Text(fmt.Sprintf("%d", count)).Style(
				style.FontSize(lk.Type.Meta), style.FontWeight(500),
				style.TextColor(theme.Ink3), style.SingleLine(true),
			)
		}
		ui.Spacer()
		if right != nil {
			right()
		}
	})
}
