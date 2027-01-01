package shell

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/bus"
	"agentlite/internal/readex"
	"agentlite/internal/theme"
	"agentlite/internal/uilab"
)

func (s *Shell) ensureActiveReadexWorkspace() (readex.Workspace, []readex.LabTab, bool) {
	svc := s.ReadexService()
	if svc == nil {
		return readex.Workspace{}, nil, false
	}
	st := s.readexState()
	list, _ := svc.ListWorkspaces()
	if len(list) == 0 && !st.seededShowcase {
		st.seededShowcase = true
		if ws, err := s.seedShowcaseReadexWorkspace(svc); err == nil {
			st.activeWorkspaceID = ws.ID
			list = []readex.Workspace{ws}
		}
	}
	if len(list) == 0 {
		return readex.Workspace{}, nil, false
	}

	var active readex.Workspace
	found := false
	if st.activeWorkspaceID != "" {
		for _, w := range list {
			if w.ID == st.activeWorkspaceID {
				active = w
				found = true
				break
			}
		}
	}
	if !found {
		active = list[0]
		st.activeWorkspaceID = active.ID
	}
	tabs, _ := svc.ListLabTabs(active.ID)
	if active.ActiveLabID == "" && len(tabs) > 0 {
		active, _ = svc.SetWorkspaceLayout(active.ID, active.LayoutMode, tabs[0].ID)
	}
	return active, tabs, true
}

// readexPageTarget resolves what the page of scope shows. A card that has
// chosen a workspace (or the list, "") keeps its choice at every width.
func (s *Shell) readexPageTarget(sc spatialScope) (ws readex.Workspace, tabs []readex.LabTab, all []readex.Workspace, ok, showDetail bool) {
	st := s.readexState()
	svc := s.ReadexService()
	if svc == nil {
		return
	}
	all, _ = svc.ListWorkspaces()
	own, chosen := sc.local("rx.ws")
	if len(all) == 0 || (!sc.compact && !chosen) {
		// Seeds the sample and repairs the active lab in SQLite, so a compact
		// card only comes here while the library is empty.
		ws, tabs, ok = s.ensureActiveReadexWorkspace()
		all, _ = svc.ListWorkspaces()
		showDetail = ok && !st.boardGalleryForced && (st.boardDetailOpen || len(all) == 1)
		return
	}
	if !chosen && !st.boardGalleryForced {
		// A fresh card opens on the briefing the Board is reading.
		if st.boardDetailOpen {
			own = st.activeWorkspaceID
		} else if len(all) == 1 {
			own = all[0].ID
		}
	}
	for _, w := range all {
		if w.ID == own {
			ws, ok, showDetail = w, true, true
			tabs, _ = svc.ListLabTabs(w.ID)
			return
		}
	}
	return
}

// openReadexWorkspace opens id on the page scope belongs to, "" for the list.
// rewrite starts it with the composer in its rewrite mode.
func (s *Shell) openReadexWorkspace(sc spatialScope, id string, rewrite bool) {
	st := s.readexState()
	st.popoverSig.Set(nil)
	if id != "" {
		key := sc.scrollKey(id)
		st.composerRewrite[key] = rewrite
		if rewrite {
			st.composerFocus = key
		}
	}
	if sc.f != nil {
		sc.set("rx.card", "")
		sc.set("rx.lab", "")
		sc.set("rx.layout", "")
		sc.set("rx.ws", id)
	} else {
		if id != "" {
			st.activeWorkspaceID = id
		}
		st.boardDetailOpen = id != ""
		st.boardGalleryForced = id == ""
	}
	st.bumpWorkspaceRev()
}

// setReadexActiveLab selects a lab tab. A compact card remembers it itself and
// never writes the workspace's layout to SQLite.
func (s *Shell) setReadexActiveLab(sc spatialScope, ws readex.Workspace, labID string) {
	if sc.compact {
		sc.set("rx.lab", labID)
	} else if svc := s.ReadexService(); svc != nil {
		_, _ = svc.SetWorkspaceLayout(ws.ID, ws.LayoutMode, labID)
	}
	s.readexState().bumpWorkspaceRev()
}

func (s *Shell) renderReadexBoardPage() {
	st := s.readexState()
	lk := curLook()
	// The Dynamic below re-runs on its own, after the surface host was reset.
	sc := s.captureSpatialScope()

	s.consoleModalRoot("rx-root", ui.Column().Key("rx-root").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.Grow(1), style.MinHeight(0),
		style.Background(theme.SurfaceLowest), modalHostStyle(),
	), func() {
		ui.Dynamic(func() {
			_ = st.wsRevSig.Get()
			scNow := sc
			if scNow.f != nil {
				if w := s.trackSurfaceCardResize(scNow.f); w > 0 {
					scNow.compact = w < spatialCompactMaxW
				}
			}
			scNow.run(func() { s.renderReadexPageBody(scNow, lk) })
		})
	})
}

func (s *Shell) renderReadexPageBody(sc spatialScope, lk theme.Look) {
	ws, tabs, allWorkspaces, ok, showDetail := s.readexPageTarget(sc)
	if sc.compact {
		if showDetail {
			s.renderReadexCompactDetail(sc, ws, tabs)
		} else {
			s.renderReadexCompactList(sc, allWorkspaces)
		}
		s.renderReadexModals(ws, sc)
		return
	}

	if !showDetail {
		s.renderReadexGalleryPage(allWorkspaces, sc)
		s.renderReadexModals(ws, sc)
		return
	}

	if !ok {
		ui.Column().Style(style.Padding(40), style.Gap(10)).Children(func() {
			ui.Text(s.tr("暂无精读空间", "No Readex workspace yet")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(s.tr("在精读列表点击「+ 新建精读」，或在对话中的任意交互图解卡片上点击「在 Intelligent UI 展开」。",
				"Click + New Readex in the library, or open any inline interactive lab in Intelligent UI.")).
				Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
		})
		s.renderReadexModals(ws, sc)
		return
	}

	v := s.newReadexPane(ws, tabs, sc)
	v.renderTopBar(len(allWorkspaces))
	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(lk.Divider), style.NoShrink(true))
	v.renderBody()
	s.renderReadexModals(ws, sc)
}

// readexPane is one build of an open workspace in one window: the Board's
// page, or a card with its own layout, scroll offsets and composer.
type readexPane struct {
	s     *Shell
	st    *readexShellState
	ws    readex.Workspace
	tabs  []readex.LabTab
	cards []readex.FollowUpCard
	sc    spatialScope
	key   string
	gen   uint64
	body  ui.Element // the two panes; floating cards are placed in it
}

func (s *Shell) newReadexPane(ws readex.Workspace, tabs []readex.LabTab, sc spatialScope) *readexPane {
	st := s.readexState()
	st.paneGen++
	v := &readexPane{s: s, st: st, ws: ws, tabs: tabs, sc: sc, key: sc.scrollKey(ws.ID), gen: st.paneGen}
	if svc := s.ReadexService(); svc != nil && ws.ID != "" {
		v.cards, _ = svc.ListCards(ws.ID)
		if st.cardGeoms == nil {
			st.cardGeoms = map[string]*ui.Signal[readexCardGeom]{}
		}
		for _, c := range v.cards {
			st.cardGeoms[c.ID] = ui.NewSignal(readexCardGeom{
				X: float32(c.FloatX),
				Y: float32(c.FloatY),
				W: float32(c.FloatW),
				H: float32(c.FloatH),
			})
		}
	}
	return v
}

func (v *readexPane) activeTab() (readex.LabTab, bool) {
	for _, tb := range v.tabs {
		if tb.ID == v.ws.ActiveLabID {
			return tb, true
		}
	}
	if len(v.tabs) > 0 {
		return v.tabs[0], true
	}
	return readex.LabTab{}, false
}

func (v *readexPane) docScroll() *ui.ScrollState {
	return v.s.consoleScrollState(v.sc.scrollKey("rx-doc:" + v.ws.ID))
}

// measuredSize reads el.Size() reactively while caching the last non-zero measurement
// per pane slot so Frame 1 of any workspace rebuild never sees {0, 0} and flashes
// floating/open card MaxHeight down to 90px.
func (v *readexPane) measuredSize(slot string, el ui.Element, fallback ui.Size) func() ui.Size {
	r := el.Size()
	k := v.key + ":" + slot
	if v.st.paneSizes == nil {
		v.st.paneSizes = map[string]ui.Size{}
	}
	ui.Watch(r.Get, func(sz, _ ui.Size) {
		if sz.Width > 0 && sz.Height > 0 {
			v.st.paneSizes[k] = sz
		}
	})
	return func() ui.Size {
		if sz := r.Get(); sz.Width > 0 && sz.Height > 0 {
			return sz
		}
		if cached, ok := v.st.paneSizes[k]; ok && cached.Width > 0 && cached.Height > 0 {
			return cached
		}
		return fallback
	}
}

func (v *readexPane) updateCachedCard(updated readex.FollowUpCard) {
	for i := range v.cards {
		if v.cards[i].ID == updated.ID {
			v.cards[i] = updated
			return
		}
	}
}

// layout is the pane's split, reading or lab mode. A floating card keeps its
// own once it has been changed there.
func (v *readexPane) layout() string {
	if v.sc.f != nil {
		if m, ok := v.sc.local("rx.layout"); ok && readex.ValidLayoutMode(m) {
			return m
		}
	}
	if readex.ValidLayoutMode(v.ws.LayoutMode) {
		return v.ws.LayoutMode
	}
	return readex.LayoutSplit
}

func (v *readexPane) setLayout(mode string) {
	if v.sc.f != nil {
		v.sc.set("rx.layout", mode)
	} else if svc := v.s.ReadexService(); svc != nil {
		if ws, err := svc.SetWorkspaceLayout(v.ws.ID, mode, v.ws.ActiveLabID); err == nil {
			v.ws = ws
		}
	}
	v.st.bumpWorkspaceRev()
}

// restoreSplit shows both panes again at the default ratio.
func (v *readexPane) restoreSplit() {
	v.st.splitSignal(v.key).Set(readexSplitDefault)
	v.setLayout(readex.LayoutSplit)
}

// focusComposer builds the composer again with the keyboard in it.
func (v *readexPane) focusComposer(rewrite bool) {
	v.st.composerRewrite[v.key] = rewrite
	v.st.composerFocus = v.key
	v.st.bumpComposer()
}

// ==================== DESKTOP: TOP BAR + SPLIT BODY ====================

func (v *readexPane) renderTopBar(total int) {
	s, st, ws, sc := v.s, v.st, v.ws, v.sc
	pill := func(key, label string, bg, fg style.Color, onClick func()) {
		ui.Box().Key(key).Role(ui.RoleButton).Label(label).Style(
			style.Padding(3, 9), style.Radius(999), style.Background(bg),
			style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Children(func() {
			ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
		}).OnClick(onClick)
	}

	ui.Row().Key("rx-topbar").Style(
		style.Width(style.Fill), style.Height(44), style.Padding(0, 14), style.Gap(8),
		style.Align(style.Center), style.Background(theme.SurfaceLowest), style.NoShrink(true),
	).Children(func() {
		s.consoleGhostBtn("rx-back-gallery", fmt.Sprintf(s.tr("← 精读列表 (%d)", "← Library (%d)"), total), func() {
			s.openReadexWorkspace(sc, "", false)
		})
		ui.Text("Intelligent UI").Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true), style.NoShrink(true))
		ui.Text("·").Style(style.FontSize(12), style.TextColor(theme.Ink3), style.NoShrink(true))
		ui.Text(ws.Title).Style(
			style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.MinWidth(0), style.SingleLine(true),
		).TooltipTruncated()

		ui.DynamicOn(func() bool {
			_, _, _ = s.revSig().Get(), st.handoffSig.Get(), s.anyActivitySig().Get()
			return v.iterating()
		}, func(iterating bool) {
			sessTitle, hasSess := s.sessionProvenanceInfo(ws.BaseSessionID)
			onClick := func() { v.focusComposer(true) }
			if hasSess {
				onClick = func() { s.jumpToOriginSessionOrCreate(ws.BaseSessionID, ws.Title, "", nil) }
			}
			switch {
			case iterating:
				label := s.tr("✦ 正在迭代本篇…", "✦ Rewriting this briefing…")
				if hasSess {
					label = fmt.Sprintf(s.tr("✦ 正在迭代（%s）↗", "✦ Iterating (%s) ↗"), truncateRunes(sessTitle, 14, "…"))
				}
				ui.Row().Key("rx-iter-pill-"+ws.ID).Role(ui.RoleButton).Label(label).Style(
					style.Padding(3, 9, 3, 6), style.Gap(5), style.Align(style.Center), style.Radius(999),
					style.Background(theme.RunBg), style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					s.renderAgentActivityOrb("rx-top-orb-"+ws.ID, ws.BaseSessionID, 16)
					ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.RunFg), style.SingleLine(true))
				}).OnClick(onClick)
			case hasSess:
				pill("rx-prov-pill-"+ws.ID, fmt.Sprintf(s.tr("💬 来源：%s ↗", "💬 Session: %s ↗"), truncateRunes(sessTitle, 16, "…")), theme.SurfaceLow, theme.Ink2, onClick)
			default:
				pill("rx-sample-pill-"+ws.ID, s.tr("✦ 内置示例", "✦ Built-in Sample"), theme.SurfaceLow, theme.Ink2, onClick)
			}
		})

		ui.Spacer()

		s.renderAILensPills("readex:"+ws.ID, ws.Title, readexDocBody(ws), "", "", false)

		svc := s.ReadexService()
		if svc == nil {
			return
		}
		v.renderVersionSelector("rx-ver-sel", false)
		s.consoleQuietBtn("rx-add-lab-btn", s.tr("+ 实验台", "+ Lab"), func() {
			st.addLabOpen = true
			st.bumpWorkspaceRev()
		})
		v.renderCollabTopBarControls()
		s.renderTearOutBtn("module:"+readexModuleID+"/"+readexPageID, "rx-tear-out")
	})
}

func (v *readexPane) renderVersionSelector(key string, compact bool) {
	s, ws := v.s, v.ws
	svc := s.ReadexService()
	if svc == nil {
		return
	}
	versions, err := svc.ListWorkspaceVersions(ws.ID)
	if err != nil || len(versions) <= 1 {
		return
	}
	curVer := max(ws.Version, 1)
	maxVer := curVer
	for _, ver := range versions {
		if ver.Version > maxVer {
			maxVer = ver.Version
		}
	}

	lk := curLook()
	viewingOlder := curVer < maxVer
	pillText := fmt.Sprintf("v%d", curVer)
	if viewingOlder {
		pillText = fmt.Sprintf("v%d / v%d", curVer, maxVer)
	}
	bg := theme.SurfaceLow
	bdCol := theme.Outline
	fg := theme.Ink2
	if lk.E >= 0.5 {
		bdCol = lk.Identity.Primary.Alpha(0.30)
		fg = lk.Identity.OnContainer
	}
	hoverBg := lk.RowHover
	if viewingOlder {
		bg = lk.Accent.Container.Over(lk.Tile)
		fg = lk.Accent.OnContainer
		bdCol = lk.Accent.Primary.Alpha(0.34)
		hoverBg = bg.Mix(theme.Ink, 0.06)
	}

	h := float32(30)
	padH := float32(11)
	fontPx := lk.Type.Meta
	if compact {
		h = 26
		padH = 9
		fontPx = 11.5
	}

	openSig := ui.NewSignal(false)
	ariaLabel := fmt.Sprintf(s.tr("切换版本 v%d", "Switch version v%d"), curVer)
	btn := ui.Row().Key(key).Role(ui.RoleButton).Label(ariaLabel).Style(
		style.Height(h), style.Padding(0, padH-2, 0, padH), style.Gap(4),
		style.Radius(999), style.Align(style.Center),
		style.Background(bg), style.BorderWidth(1), style.BorderColor(bdCol),
		style.Hover(style.Background(hoverBg)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Children(func() {
		ui.Text(pillText).Style(
			style.FontSize(fontPx), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true),
		)
		ui.Icon(lucide.ChevronDown()).Style(
			style.FontSize(12), style.TextColor(fg), style.NoShrink(true),
		)
	}).OnClick(func() {
		openSig.Set(!openSig.Peek())
	})

	ui.PopoverBase(btn, openSig, func(panel ui.Element) {
		panel.Key(key + "-pop").Style(
			style.Width(276), style.MaxHeight(310), style.Padding(6), style.Radius(14), style.Gap(4),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(theme.Elev2), style.Overflow(style.Scroll),
		)
		ui.Row().Style(
			style.Width(style.Fill), style.Padding(4, 8, 4, 8), style.Align(style.Center),
		).Children(func() {
			ui.Text(s.tr("选择版本", "Select Version")).Style(
				style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1),
			)
			ui.Text(fmt.Sprintf(s.tr("共 %d 版", "%d versions"), len(versions))).Style(
				style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true),
			)
		})
		ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
			for _, ver := range versions {
				ver := ver
				rowBg := style.Transparent
				rowFg := theme.Ink
				subFg := theme.Ink3
				if ver.Current {
					rowBg = theme.SecContainer
					rowFg = theme.OnSecContainer
					subFg = theme.OnSecContainer.Alpha(0.76)
				}
				note := strings.TrimSpace(ver.Note)
				if note == "" {
					if ver.Version == 1 {
						note = s.tr("初始版本", "Initial version")
					} else if strings.TrimSpace(ver.Title) != "" {
						note = strings.TrimSpace(ver.Title)
					} else {
						note = fmt.Sprintf(s.tr("第 %d 版", "Version %d"), ver.Version)
					}
				}
				rowLabel := fmt.Sprintf(s.tr("切换到 v%d", "Switch to v%d"), ver.Version)
				ui.Row().Key(fmt.Sprintf("%s-v%d", key, ver.Version)).Role(ui.RoleButton).Label(rowLabel).Style(
					style.Width(style.Fill), style.Padding(7, 9), style.Gap(8),
					style.Radius(10), style.Align(style.Center), style.Background(rowBg),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Children(func() {
					ui.Text(fmt.Sprintf("v%d", ver.Version)).Style(
						style.FontSize(12), style.FontWeight(600), style.TextColor(rowFg), style.NoShrink(true),
					)
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
						ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Text(note).Style(
								style.FontSize(12), style.FontWeight(500), style.TextColor(rowFg),
								style.Grow(1), style.MinWidth(0), style.SingleLine(true),
							).TooltipTruncated()
							if ver.Latest {
								ui.Text(s.tr("最新", "Latest")).Style(
									style.FontSize(10.5), style.FontWeight(600), style.TextColor(subFg), style.NoShrink(true),
								)
							}
						})
						if ts := formatArtifactShortTime(ver.UpdatedAt); ts != "" {
							ui.Text(ts).Style(
								style.FontSize(10.5), style.TextColor(subFg), style.SingleLine(true),
							)
						}
					})
					if ver.Current {
						ui.Icon(lucide.Check()).Style(
							style.FontSize(13.5), style.TextColor(rowFg), style.NoShrink(true),
						)
					}
				}).OnClick(func() {
					openSig.Set(false)
					s.switchReadexWorkspaceVersion(ws, v.tabs, ver.Version)
				})
			}
		})
	}, ui.Placement{Side: ui.SideBottom, Offset: 6, EdgeMargin: 8})
}

// iterating reports whether the workspace is being rewritten, or its session is
// at work on anything else.
func (v *readexPane) iterating() bool {
	if v.ws.BaseSessionID != "" && v.s.isSessionActivelyRunning(v.ws.BaseSessionID) {
		v.st.endWorkspaceHandoff(v.ws.ID) // the session tells from here on
		return true
	}
	return v.st.isWorkspaceIterating(v.ws.ID)
}

func (v *readexPane) renderBody() {
	mode := v.layout()
	paneStyle := style.Of(
		style.MinWidth(0), style.Height(style.Fill), style.MinHeight(0), style.Overflow(style.Clip),
	)
	body := ui.Row().Key("rx-panes-"+v.ws.ID).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		style.Position(style.Relative), style.Overflow(style.Clip),
	)
	v.body = body
	body.Children(func() {
		switch mode {
		case readex.LayoutLab:
			ui.Column().Key("rx-left").Style(paneStyle, style.Grow(1)).Children(func() {
				v.renderLabPane(true)
				v.renderFooter()
			})
			v.renderRestorePill(false)
		case readex.LayoutReading:
			ui.Column().Key("rx-right").Style(paneStyle, style.Grow(1)).Children(func() {
				v.renderReadingPane()
				v.renderFooter()
			})
			v.renderRestorePill(true)
		default:
			ratio := v.st.splitSignal(v.key)
			ui.Column().Key("rx-left").Style(paneStyle, style.NoShrink(true),
				style.Width(func() style.Length { return style.Percent(ratio.Get() * 100) }),
			).Children(func() { v.renderLabPane(false) })
			v.renderDivider(ratio)
			ui.Column().Key("rx-right").Style(paneStyle, style.Grow(1), style.Basis(0)).Children(func() {
				v.renderReadingPane()
				v.renderFooter()
			})
		}
		v.renderFloatingCards()
	})
}

// renderDivider drags the split. Letting go near an edge folds that pane.
func (v *readexPane) renderDivider(ratio *ui.Signal[float32]) {
	lk := curLook()
	var down bool
	var startX, startRatio float32
	ui.Row().Key("rx-divider").Role(ui.RoleSeparator).Label(v.s.tr("拖动调整左右分栏，双击复原", "Drag to resize, double-click to reset")).Style(
		style.Width(6), style.Height(style.Fill), style.NoShrink(true), style.Justify(style.Center),
		style.Background(theme.SurfaceLowest), style.Hover(style.Background(theme.SurfaceHigh)),
		style.Cursor(style.CursorResizeEW),
	).Children(func() {
		ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(lk.Divider))
	}).OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button != 0 {
				return
			}
			if ev.Clicks == 2 {
				ratio.Set(readexSplitDefault)
				return
			}
			down, startX, startRatio = true, ev.Window.X, ratio.Peek()
		case ui.PointerMove:
			if w := v.body.Bounds().W; down && w > 0 {
				ratio.Set(min(max(startRatio+(ev.Window.X-startX)/w, 0.02), 0.98))
			}
		case ui.PointerRelease:
			if !down {
				return
			}
			down = false
			switch r := ratio.Peek(); {
			case r < readexSplitSnapLo:
				v.setLayout(readex.LayoutReading)
			case r > readexSplitSnapHi:
				v.setLayout(readex.LayoutLab)
			}
		case ui.PointerCancel:
			if down {
				down = false
				ratio.Set(startRatio)
			}
		}
	})
}

// renderRestorePill is the handle left at the edge a pane was folded into.
func (v *readexPane) renderRestorePill(left bool) {
	icon, side, label := lucide.PanelRightOpen(), style.Right(0), v.s.tr("恢复双栏：显示正文", "Show the text again")
	if left {
		icon, side, label = lucide.PanelLeftOpen(), style.Left(0), v.s.tr("恢复双栏：显示实验台", "Show the lab again")
	}
	ui.Box().Key("rx-restore-split").Role(ui.RoleButton).Label(label).Tooltip(label).Style(
		style.Position(style.Absolute), side, style.Top(style.Percent(42)), style.ZIndex(28),
		style.Width(20), style.Height(56), style.Radius(8),
		style.Align(style.Center), style.Justify(style.Center),
		style.Background(theme.SurfaceContainer), style.Hover(style.Background(theme.SurfaceHigh)),
		style.Cursor(style.CursorPointer),
	).Children(func() {
		ui.Icon(icon).Style(style.FontSize(12), style.TextColor(theme.Ink2))
	}).OnClick(v.restoreSplit)
}

// ==================== REWRITING THE WORKSPACE ====================

// dispatchReadexWorkspaceIteration saves a revision and asks the workspace's
// session to rewrite it in place. The user stays on the page unless
// switchToChat. It reports whether the request went out.
func (s *Shell) dispatchReadexWorkspaceIteration(ws readex.Workspace, tabs []readex.LabTab, instruction, note string, switchToChat bool) bool {
	instruction = strings.TrimSpace(instruction)
	svc := s.ReadexService()
	if svc == nil || instruction == "" {
		return false
	}
	st := s.readexState()
	if err := s.saveReadexRevision(ws, tabs, note); err != nil {
		s.toast(s.tr("无法保存改写前的版本，已取消改写：", "Could not save the current version, rewrite canceled: ") + err.Error())
		return false
	}

	var activeTab *readex.LabTab
	for i := range tabs {
		if tabs[i].ID == ws.ActiveLabID {
			activeTab = &tabs[i]
			break
		}
	}
	if activeTab == nil && len(tabs) > 0 {
		activeTab = &tabs[0]
	}

	prompt := fmt.Sprintf("[Intelligent UI 精读空间迭代请求 · workspace_id=%s · 标题=%q]\n", ws.ID, ws.Title)
	if activeTab != nil {
		inst := s.readexLabInstance(ws.ID, *activeTab)
		prompt += fmt.Sprintf("当前激活实验台: lab_id=%q, title=%q, 当前参数快照: %s\n", activeTab.ID, activeTab.Title, encodeLabValuesJSON(inst.ValuesCopy()))
	}
	prompt += fmt.Sprintf("用户迭代要求：%s\n\n请先调用 `tool_search(\"module_control\")`，先按需用 `module_control(action:\"call\", module_id:\"readex\", module_action:\"get\", params:{\"workspace_id\":%q})` 读取当前正文与 `<Lab>` 源码，再通过 `module_control(action:\"call\", module_id:\"readex\", module_action:\"update\", params:{\"workspace_id\":%q, ...})` 原地更新精读正文和/或左侧 `<Lab>` 交互图解（保留有效的 `$...$` / `$$...$$` 公式、`lab://set?...` 参数链接与 120Hz `<Lab>` 语法）。",
		instruction, ws.ID, ws.ID)

	targetSID := strings.TrimSpace(ws.BaseSessionID)
	exists := targetSID != "" && s.sessionByID(targetSID) != nil
	sent := s.tr("已发送改写指令，完成后本页自动刷新，可在右上角切换版本", "Rewrite sent; this page refreshes when done and versions can be switched at top right")
	if exists && !switchToChat && s.activeSessID() != targetSID && s.backendFactory != nil {
		// Another chat is open: leave it open and work in the background.
		if !s.sendFromSessionCard(targetSID, prompt) {
			return false
		}
		s.beginReadexHandoff(ws.ID)
	} else {
		prevView := s.console.view
		if !exists {
			s.startSideChat(s.tr("精读 · ", "Readex · ")+truncateRunes(ws.Title, 18, "…"), "")
			if sid := s.activeSessID(); sid != "" {
				_, _ = svc.SetWorkspaceBaseSession(ws.ID, sid, "")
			}
		} else if s.activeSessID() != targetSID {
			s.switchSession(targetSID)
		}
		if switchToChat {
			s.console.open = true
			s.consoleSwitchView(cViewChat)
		} else if s.console.view != prevView {
			s.consoleSwitchView(prevView)
		}
		s.dispatchAttachmentsWithContext(prompt, "readex-iterate", false, nil, nil, false, "")
	}
	s.toast(sent)
	st.bumpWorkspaceRev()
	s.invalidate()
	return true
}

func (s *Shell) renderReadexGalleryPage(all []readex.Workspace, sc spatialScope) {
	st := s.readexState()
	svc := s.ReadexService()
	lk := curLook()
	accent := s.consoleAccent()
	filterMode := st.galleryFilter
	if filterMode == "" {
		filterMode = "all"
	}

	ui.Column().Key("rx-gallery-page").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Padding(12, 16, 14, 16), style.Gap(10), style.Background(lk.Canvas),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true), style.NoShrink(true)).Children(func() {
			ui.Text("Intelligent UI").Style(
				style.Font(theme.Display), style.FontSize(lk.Type.Title),
				style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true),
			)
			s.consolePill(fmt.Sprintf(s.tr("%d 篇精读", "%d spaces"), len(all)), theme.SurfaceContainer, theme.Ink2)
			ui.Text("Readex · 120Hz 参数仿真 · 2D/3D 流形 · 原生数学公式 · 悬浮追问卡栈").Style(
				style.FontSize(12), style.TextColor(theme.Ink3), style.SingleLine(true),
			)
			ui.Spacer()
			s.consolePrimaryBtn("rx-gal-new-btn", s.tr("+ 新建精读", "+ New Readex"), func() {
				st.newWsOpen = true
				st.bumpWorkspaceRev()
			})
			s.consoleQuietBtn("rx-gal-back-mod", s.tr("← 返回模块", "← Modules"), func() {
				s.openExtensionsTab("modules")
			})
			s.renderTearOutBtn("module:"+readexModuleID+"/"+readexPageID, "rx-gal-tear-out")
		})

		if len(all) == 0 {
			ui.Column().Style(style.Padding(32), style.Gap(10)).Children(func() {
				ui.Text(s.tr("暂无精读空间", "No Readex workspace yet")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("点击右上角「+ 新建精读」，或在任意聊天中的 ```readex 交互图解卡片上点击「在 Intelligent UI 展开」。",
					"Click + New Readex above, or expand any inline ```readex lab from a chat thread.")).
					Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
			})
			return
		}

		ui.Row().Key("rx-gallery-filter-bar").Style(
			style.Width(style.Fill), style.Gap(8), style.Align(style.Center), style.Wrap(true), style.NoShrink(true),
		).Children(func() {
			s.bindInput("rx:gallery:q", &st.galleryQuery, func(string) { st.bumpWorkspaceRev() }).
				Placeholder(s.tr("搜索精读主题、正文关键词或来源会话…", "Search Readex spaces or origin session…")).
				Key("rx-gallery-search").Style(style.Width(280), s.consoleInputStyle())

			sgTabStrip("rx-gallery-filter", []sgTab{
				{ID: "all", Label: s.tr("全部", "All")},
				{ID: "session", Label: s.tr("对话生成", "From Chats")},
				{ID: "sample", Label: s.tr("内置示例 / 独立", "Samples / Standalone")},
			}, filterMode, false, func(next string) {
				st.galleryFilter = next
				st.bumpWorkspaceRev()
			})
		})

		filtered := s.filterReadexWorkspaces(all, filterMode)

		ui.ScrollView().Key("rx-gallery-scroll").TrackScroll(s.consoleScrollState("rx:gallery")).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Padding(2, 2, 16, 2)).Children(func() {
				if len(filtered) == 0 {
					ui.Text(s.tr("没有匹配的精读空间。", "No matching Readex workspaces.")).Style(
						style.FontSize(12.5), style.TextColor(theme.Ink3), style.Padding(18, 4),
					)
					return
				}
				for _, item := range filtered {
					item := item
					sessTitle, hasSess := s.sessionProvenanceInfo(item.BaseSessionID)
					var labCount, cardCount int
					if svc != nil {
						if l, err := svc.ListLabTabs(item.ID); err == nil {
							labCount = len(l)
						}
						if c, err := svc.ListCards(item.ID); err == nil {
							cardCount = len(c)
						}
					}
					openThis := func() { s.openReadexWorkspace(sc, item.ID, false) }

					ui.Row().Key("rx-card-"+item.ID).Style(
						style.Width(style.Fill), style.Padding(12, 14), style.Radius(12), style.Gap(12),
						style.Align(style.Center), style.Wrap(true),
						style.Background(theme.SurfaceLowest),
						style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Box().Style(
							style.Width(36), style.Height(36), style.Radius(10),
							style.Background(accent.Container), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
						).Children(func() {
							ui.Icon(lucide.BookOpen()).Style(style.FontSize(16), style.TextColor(accent.OnContainer))
						})

						ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(4)).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
								ui.Text(item.Title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
								s.consolePill(fmt.Sprintf(s.tr("%d 个实验台", "%d labs"), labCount), lk.Identity.Container, lk.Identity.OnContainer)
								if cardCount > 0 {
									s.consolePill(fmt.Sprintf(s.tr("%d 张追问卡", "%d cards"), cardCount), theme.SurfaceContainer, theme.Ink2)
								}
							})

							ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
								if hasSess {
									ui.Box().Key("rx-card-sess-"+item.ID).Role(ui.RoleButton).Style(
										style.Padding(2, 7), style.Radius(999), style.Background(theme.SurfaceLow),
										style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
									).Children(func() {
										ui.Text(fmt.Sprintf(s.tr("💬 来源会话：%s ↗", "💬 Session: %s ↗"), sessTitle)).Style(
											style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2),
										)
									}).OnClick(func() {
										s.jumpToOriginSessionOrCreate(item.BaseSessionID, item.Title, "", nil)
									})
								} else {
									ui.Text(s.tr("来源：✦ 内置示例", "Origin: ✦ Built-in Sample")).Style(
										style.FontSize(11.5), style.TextColor(theme.Ink3),
									)
								}
								if ts := formatArtifactShortTime(item.UpdatedAt); ts != "" {
									ui.Text(s.tr("更新于 ", "Updated ")+ts).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
								}
							})
						})

						ui.Row().Style(style.Align(style.Center), style.Gap(6), style.NoShrink(true)).Children(func() {
							s.consolePrimaryBtn("rx-card-open-"+item.ID, s.tr("打开精读", "Open"), openThis)
							s.consoleQuietBtn("rx-card-iter-"+item.ID, s.tr("✦ 迭代改写", "✦ Iterate"), func() {
								s.openReadexWorkspace(sc, item.ID, true)
							})
							if len(all) > 1 && svc != nil {
								s.consoleQuietBtn("rx-card-del-"+item.ID, s.tr("删除", "Delete"), func() {
									_ = svc.DeleteWorkspace(item.ID)
									if st.activeWorkspaceID == item.ID {
										st.activeWorkspaceID = ""
										st.boardDetailOpen = false
									}
									s.toast(s.tr("已删除精读空间：", "Deleted Readex workspace: ") + item.Title)
									st.bumpWorkspaceRev()
								})
							}
						})
					})
				}
			})
		})
	})
}

// filterReadexWorkspaces applies the gallery's origin filter and search text.
func (s *Shell) filterReadexWorkspaces(all []readex.Workspace, filterMode string) []readex.Workspace {
	st := s.readexState()
	q := strings.ToLower(strings.TrimSpace(s.strSig("rx:gallery:q", &st.galleryQuery).Peek()))
	var filtered []readex.Workspace
	for _, item := range all {
		sessTitle, hasSess := s.sessionProvenanceInfo(item.BaseSessionID)
		if filterMode == "session" && !hasSess {
			continue
		}
		if filterMode == "sample" && hasSess {
			continue
		}
		if q != "" &&
			!strings.Contains(strings.ToLower(item.Title), q) &&
			!strings.Contains(strings.ToLower(item.DocMarkdown), q) &&
			!strings.Contains(strings.ToLower(sessTitle), q) {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered
}

// ==================== COMPACT PHONE SHELL (cards narrower than 768px) ====================

func (s *Shell) renderReadexCompactList(sc spatialScope, all []readex.Workspace) {
	st := s.readexState()
	ui.Column().Key("rx-compact-list").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0), style.Gap(8),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			s.bindInput("rx:gallery:q", &st.galleryQuery, func(string) { st.bumpWorkspaceRev() }).
				Placeholder(s.tr("搜索精读…", "Search briefings…")).
				Key("rx-compact-search").Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
			s.consoleTintedBtn("rx-compact-new", s.tr("+ 新建", "+ New"), func() {
				st.newWsOpen = true
				st.bumpWorkspaceRev()
			})
		})
		modes := []string{"all", "session", "sample"}
		active := 0
		for i, m := range modes {
			if m == st.galleryFilter {
				active = i
			}
		}
		s.consoleFilterChips("rx-compact-filter", []string{
			s.tr("全部", "All"), s.tr("对话生成", "From Chats"), s.tr("内置示例 / 独立", "Samples / Standalone"),
		}, active, func(i int) {
			st.galleryFilter = modes[i]
			st.bumpWorkspaceRev()
		})
		filtered := s.filterReadexWorkspaces(all, modes[active])
		if len(filtered) == 0 {
			fine(s.tr("没有匹配的精读空间。", "No matching Readex workspaces."))
			return
		}
		ui.ScrollView().Key("rx-compact-scroll").TrackScroll(s.consoleScrollState(sc.scrollKey("rx:compact"))).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Padding(0, 0, 12, 0)).Children(func() {
				for _, item := range filtered {
					item := item
					meta := s.tr("内置示例 / 独立", "Sample / Standalone")
					if title, ok := s.sessionProvenanceInfo(item.BaseSessionID); ok {
						meta = title
					}
					if ts := formatArtifactShortTime(item.UpdatedAt); ts != "" {
						meta = ts + " · " + meta
					}
					s.compactGalleryRow("rx-compact-"+item.ID, lucide.BookOpen(), item.Title, meta, "", func() {
						s.openReadexWorkspace(sc, item.ID, false)
					})
				}
			})
		})
	})
}

const (
	readexTabRead = "read"
	readexTabLab  = "lab"
	readexTabQA   = "qa"
)

// renderReadexCompactDetail is one briefing: 正文 | 实验台 | 追问(N).
func (s *Shell) renderReadexCompactDetail(sc spatialScope, ws readex.Workspace, tabs []readex.LabTab) {
	if lab := sc.get("rx.lab", ""); lab != "" {
		ws.ActiveLabID = lab // this copy only
	}
	v := s.newReadexPane(ws, tabs, sc)
	cards := v.cards
	tab := sc.get("rx.tab", readexTabRead)
	qaLabel := s.tr("追问", "Q&A")
	if len(cards) > 0 {
		qaLabel = fmt.Sprintf("%s(%d)", qaLabel, len(cards))
	}

	ui.Column().Key("rx-compact-"+ws.ID).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
	).Children(func() {
		s.compactItemHeader("rx-compact-hd", s.tr("← 精读列表", "← Library"), ws.Title, func() {
			s.openReadexWorkspace(sc, "", false)
		}, func() {
			v.renderVersionSelector("rx-compact-ver", true)
		}, "")
		ui.Box().Style(style.Width(style.Fill), style.Padding(6, 0), style.NoShrink(true)).Children(func() {
			sgTabStrip("rx-compact-tabs", []sgTab{
				{ID: readexTabRead, Label: s.tr("正文", "Read")},
				{ID: readexTabLab, Label: s.tr("实验台", "Lab")},
				{ID: readexTabQA, Label: qaLabel},
			}, tab, true, func(id string) { sc.set("rx.tab", id) })
		})
		ui.Column().Key("rx-compact-pane-"+tab).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip),
		).Children(func() {
			switch tab {
			case readexTabLab:
				v.renderLabPane(false)
				v.renderFooter()
			case readexTabQA:
				open := sc.get("rx.card", "")
				for _, card := range cards {
					if card.ID == open {
						s.renderReadexQAThread(ws, tabs, card, sc, func() { sc.set("rx.card", "") })
						return
					}
				}
				s.renderReadexCompactQAList(ws, cards, sc)
				v.renderFooter()
			default:
				v.renderReadingPane()
				v.renderFooter()
			}
		})
	})
}

func (s *Shell) renderReadexCompactQAList(ws readex.Workspace, cards []readex.FollowUpCard, sc spatialScope) {
	ui.ScrollView().Key("rx-compact-qa").TrackScroll(s.consoleScrollState(sc.scrollKey("rx:qa:"+ws.ID))).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Padding(2, 0, 12, 0)).Children(func() {
			if len(cards) == 0 {
				emptyState(s.tr("还没有追问。在正文中划选句子或点击公式即可提问。", "No questions yet. Select text or tap a formula to ask."))
			}
			for _, card := range cards {
				card := card
				quote := truncateRunes(strings.ReplaceAll(card.QuoteText, "\n", " "), 48, "…")
				s.compactGalleryRow("rx-compact-qa-"+card.ID, lucide.MessageCircle(), card.Title, quote, readexQASurfaceID(ws, card), func() {
					sc.set("rx.card", card.ID)
				})
			}
		})
	})
}

// showReadexCard brings a new question forward in a compact card. The Board
// shows it beside its passage or above the composer.
func (s *Shell) showReadexCard(sc spatialScope, cardID string) {
	if !sc.compact || cardID == "" {
		return
	}
	sc.set("rx.card", cardID)
	sc.set("rx.tab", readexTabQA)
	s.readexState().bumpWorkspaceRev()
}

// renderReadexQAThread is one Q&A card filling its container: a tab page of the
// compact shell, or a card torn out alone (onBack is nil, the frame has the title).
func (s *Shell) renderReadexQAThread(ws readex.Workspace, tabs []readex.LabTab, card readex.FollowUpCard, sc spatialScope, onBack func()) {
	st := s.readexState()
	ui.Column().Key("rx-thread-"+card.ID).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.Grow(1), style.MinHeight(0),
	).Children(func() {
		if onBack != nil {
			s.compactItemHeader("rx-thread-hd", s.tr("← 追问", "← Q&A"), card.Title, onBack, func() {
				iconBtn("rx-thread-arch-"+card.ID, s.tr("归档追问卡", "Archive card"), iconClose, iconStyle{
					size: 26, iconPx: 12, fg: theme.Ink3, hover: theme.SurfaceHigh,
				}).OnClick(func() {
					if svc := s.ReadexService(); svc != nil {
						_, _ = svc.SetCardState(card.ID, readex.CardArchived)
						onBack()
						st.bumpWorkspaceRev()
					}
				})
			}, readexQASurfaceID(ws, card))
		}
		s.renderReadexCardAnchor(ws, tabs, card, sc)
		scrollKey := sc.scrollKey("rx-thread:" + card.ID)
		ui.ScrollView().Key("rx-thread-sv-"+card.ID).TrackScroll(s.consoleScrollState(scrollKey)).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			sig := st.cardSignal(card.SessionID)
			ui.Dynamic(func() {
				_ = sig.Get()
				s.renderReadexCardMessages(card)
			})
		})
		s.renderReadexCardActions(ws, tabs, card)
		s.renderReadexCardComposer(card)
	})
}

// ==================== LEFT PANE: INTERACTIVE PARAMETER LABS ====================

// readexLabMount mounts a workspace lab. Every window that uses it shares one
// LabInstance, so the sliders are mirrored live.
func (s *Shell) readexLabMount(ws readex.Workspace, tab readex.LabTab, onAsk func(uilab.LabStateSnapshot)) readexLabMountSpec {
	initVals, _ := tab.LiveValues()
	return readexLabMountSpec{
		SessionID:      "readex-ws-" + ws.ID,
		MsgKey:         "labtab-" + tab.ID,
		LabSlot:        tab.ID,
		WorkspaceID:    ws.ID,
		WorkspaceLabID: tab.ID,
		InitialValues:  initVals,
		RawFn:          func() string { return tab.Source },
		StreamingFn:    func() bool { return false },
		InWorkspace:    true,
		OnAskWithParams: func(_ *uilab.LabInstance, snap uilab.LabStateSnapshot, _ string) {
			onAsk(snap)
		},
	}
}

func (v *readexPane) renderLabTabs(active readex.LabTab, hasActive bool) {
	s, st, sc := v.s, v.st, v.sc
	lk := curLook()
	ui.Row().Key("rx-lab-tabs").Style(
		style.Width(style.Fill), style.MinHeight(40), style.Padding(6, 12), style.Gap(6),
		style.Align(style.Center), style.Background(theme.SurfaceLow),
		style.BorderWidth(0, 0, 1, 0), style.BorderColor(lk.Divider), style.NoShrink(true), style.Wrap(true),
	).Children(func() {
		for _, tb := range v.tabs {
			tb := tb
			bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
			if hasActive && tb.ID == active.ID {
				bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
			}
			ui.Row().Key("rx-ltab-"+tb.ID).Style(
				style.Height(28), style.Padding(0, 10), style.Radius(999), style.Gap(5), style.Align(style.Center),
				style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(tb.Title).Children(func() {
				ui.Text(truncateRunes(tb.Title, 22, "…")).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
				if len(v.tabs) > 1 {
					ui.Box().Key("rx-ltab-del-"+tb.ID).Style(style.Padding(0, 3), style.Radius(999)).
						Role(ui.RoleButton).Label(s.tr("关闭实验标签", "Close lab tab")).Children(func() {
						ui.Text("×").Style(style.FontSize(12), style.TextColor(theme.Ink3))
					}).OnClick(func() {
						if svc := s.ReadexService(); svc != nil {
							_ = svc.DeleteLabTab(tb.ID)
							st.bumpWorkspaceRev()
						}
					})
				}
			}).OnClick(func() { s.setReadexActiveLab(sc, v.ws, tb.ID) })
		}
		if sc.compact { // the desktop has this in its top bar
			s.consoleGhostBtn("rx-add-lab-btn", s.tr("+ 实验", "+ Lab"), func() {
				st.addLabOpen = true
				st.bumpWorkspaceRev()
			})
		}
		if hasActive {
			ui.Spacer()
			s.spatialPeelBtn("rx-lab-peel", readexLabSurfaceID(v.ws, active))
		}
	})
}

// renderLabPane is the active lab. withDocked also shows the open docked card,
// for when there is no reading pane to show it.
func (v *readexPane) renderLabPane(withDocked bool) {
	s := v.s
	lk := curLook()
	active, hasActive := v.activeTab()
	if len(v.tabs) > 1 || v.sc.compact {
		v.renderLabTabs(active, hasActive)
	}

	stage := ui.Column().Key("rx-lab-stage").Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		style.Position(style.Relative), style.Overflow(style.Clip),
	)
	stage.Children(func() {
		scrollKey := "rx-lab-scroll:" + v.ws.ID
		if hasActive {
			scrollKey += ":" + active.ID
		}
		ui.ScrollView().Key(scrollKey).TrackScroll(s.consoleScrollState(v.sc.scrollKey(scrollKey))).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Background(theme.SurfaceLow),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(14, 14, 24, 14), style.Gap(12)).Children(func() {
				if !hasActive {
					ui.Column().Style(
						style.Width(style.Fill), style.Padding(28, 18), style.Radius(lk.ROuter), style.Gap(8),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
					).Children(func() {
						ui.Text(s.tr("当前精读空间尚无交互实验台", "No interactive lab tab yet")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("点击「+ 实验」添加 <Lab> 仿真，或在底部输入框切到「✦ 改写」描述你想观察的参数模型。",
							"Click + Lab, or switch the composer to ✦ Rewrite and describe the model you want to explore.")).
							Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
					})
					return
				}
				s.renderReadexLabSurface(s.readexLabMount(v.ws, active, func(uilab.LabStateSnapshot) {
					v.st.setLabAttach(active.ID, readexLabAttachOn)
					v.focusComposer(false)
				}))
				s.readexLabInstance(v.ws.ID, active).SetOnJumpAnchor(v.jumpToAnchor)
			})
		})
		if withDocked {
			v.renderDockedOpenCard(stage, func() float32 { return 0 })
		}
	})
}

// ==================== RIGHT PANE: READING + ANCHORED CARDS ====================

const (
	readexRailBubbleW  = float32(32)  // the rail with numbered bubbles in it
	readexRailTickW    = float32(14)  // the rail with only edge ticks
	readexWideStageW   = float32(900) // resting anchored cards get a margin for capsules from here on
	readexCapsuleW     = float32(200)
	readexCapsuleGap   = float32(40)
	readexBubbleGap    = float32(28)
	readexDragMinDist2 = float32(16) // 4px, squared

	readexCardDefaultW = float32(408)
	readexCardMinW     = float32(300)
	readexCardMaxW     = float32(880)
	readexCardMinH     = float32(230)
)

// hasRestingAnchoredCards reports whether a card rests beside its passage and
// so needs room next to the text.
func (v *readexPane) hasRestingAnchoredCards() bool {
	return slices.ContainsFunc(v.anchoredByY(), func(c readex.FollowUpCard) bool { return c.State != readex.CardOpen })
}

// railHasTicks reports whether the rail can have a tick to show: for an
// anchored card, a floating one that has a passage, or a callout of the active
// lab that names a section, showing or not.
func (v *readexPane) railHasTicks() bool {
	if v.sc.compact {
		return false
	}
	if len(v.anchoredByY()) > 0 {
		return true
	}
	for _, c := range v.cardsPlaced(readex.PlacementFloating) {
		if c.AnchorY > 0 {
			return true
		}
	}
	tab, ok := v.activeTab()
	if !ok {
		return false
	}
	compiled := uilab.Compile(tab.Source, false)
	return compiled != nil && compiled.Spec != nil &&
		slices.ContainsFunc(compiled.Spec.Callouts, func(c uilab.CalloutSpec) bool { return c.Anchor != "" })
}

// renderReadingPane is the document with what is pinned to its passages. The
// text gets the whole width until a card rests beside it.
func (v *readexPane) renderReadingPane() {
	stage := ui.Row().Key("rx-read-stage-"+v.ws.ID).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		style.Position(style.Relative), style.Overflow(style.Clip),
		style.Background(theme.SurfaceLowest),
	)
	stage.Children(func() {
		stageSz := v.measuredSize("read-stage", stage, ui.Size{Width: 720, Height: 760})
		size := stage.Size()
		// The pane is built again whenever a card or the lab changes.
		resting := !v.sc.compact && v.hasRestingAnchoredCards()
		ticks := v.railHasTicks()
		wide := ui.NewMemo(func() bool { return resting && stageSz().Width >= readexWideStageW })
		railW := ui.NewMemo(func() float32 {
			switch {
			case resting && !wide.Get():
				return readexRailBubbleW
			case ticks:
				return readexRailTickW
			}
			return 0
		})
		v.renderDocument(wide)
		if !v.sc.compact {
			if ticks {
				v.renderRail(size, railW)
			}
			v.renderAnchoredCards(stageSz, wide, railW)
			v.renderDockedOpenCard(stage, railW.Get)
		}
		v.renderPopover(size, railW)
	})
}

// renderDocument is the scrolling text: select a passage or click a formula to
// ask about it.
func (v *readexPane) renderDocument(wide *ui.Memo[bool]) {
	s, st, ws := v.s, v.st, v.ws
	scroll := v.docScroll()
	docSV := ui.ScrollView().Key("rx-doc-sv-"+ws.ID).TrackScroll(scroll).Style(
		style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill), style.MinHeight(0),
	)
	docSV.Children(func() {
		docCol := ui.Column().Key("rx-doc-col-"+ws.ID).Style(
			style.Width(style.Fill), style.Margin(0, style.AutoMargin), style.Gap(12),
			style.Dynamic(func() style.Attr {
				switch {
				case v.sc.compact:
					return style.Of(style.MaxWidth(960), style.Padding(20, 16, 32, 16))
				case wide.Get():
					return style.Of(style.MaxWidth(980), style.Padding(24, readexCapsuleW+16, 64, 28))
				}
				return style.Of(style.MaxWidth(960), style.Padding(24, 28, 64, 28))
			}),
		)

		// Formulas report no element, so the press tells where they are. A
		// selection made with the keyboard opens nothing: it would lose the
		// focus after its first character.
		var pressY float32
		var byPointer bool
		docCol.ObserveInput(func(ev ui.InputEvent) {
			switch ev.Kind {
			case ui.InputPointerDown:
				pressY, byPointer = ev.Y, true
			case ui.InputKeyDown:
				byPointer = false
			}
		})
		docCol.Selectable()
		ui.Watch(func() string {
			parts := docCol.SelectedTexts()
			if docCol.Selecting() {
				return ""
			}
			return readexSelectedText(parts)
		}, func(text, _ string) {
			parts := docCol.SelectedTexts()
			if text == "" || !byPointer || len(parts) == 0 {
				return
			}
			first, last := parts[0].Element.Bounds(), parts[len(parts)-1].Element.Bounds()
			view, y := docSV.Bounds(), scroll.Y()
			p := readexPopover{Kind: readex.SourceSelection, Quote: text, AnchorY: y + 80, BelowY: y + 80}
			if view.H > 0 && first.H > 0 {
				p.AnchorY = max(first.Y-view.Y+y, 0)
				p.BelowY = last.Y + last.H - view.Y + y
			}
			v.openPopover(p)
		})

		docCol.Children(func() {
			opts := s.configureReadexFormulaClick(s.wbMarkdownOpts(), func(tex string) {
				if tex = strings.TrimSpace(tex); tex == "" {
					return
				}
				y := pressY
				if y <= 0 {
					y = scroll.Y() + 80
				}
				v.openPopover(readexPopover{Kind: readex.SourceFormula, Quote: tex, AnchorY: max(y-14, 0), BelowY: y + 18})
			})
			c := ui.Current()
			prevLink := opts.OnLink
			var view *markdown.ViewElement
			opts.OnLink = func(url string) {
				switch {
				case strings.HasPrefix(strings.ToLower(strings.TrimSpace(url)), "lab://"):
					v.followLabLink(url)
				case prevLink != nil:
					prevLink(url)
				case strings.HasPrefix(url, "#"):
					view.ScrollToAnchor(url)
				case ui.SafeToOpen(url):
					c.OpenURL(url)
				}
			}
			opts.AnchorBlock = readexAnchorBlock

			doc := readexDocBody(ws)
			rxDocKey := "readex:" + ws.ID
			s.TrackDocDependencies(rxDocKey, doc)
			onApplyRxDoc := func(updated string) {
				if svc := s.ReadexService(); svc != nil && ws.ID != "" {
					_, _ = svc.UpdateWorkspaceDoc(ws.ID, ws.DocTitle, updated, ws.DocArtifactID, ws.DocRevisionID)
					st.bumpWorkspaceRev()
				}
			}
			if v.sc.compact {
				s.renderAILensStrip(rxDocKey, ws.Title, doc, "", "", nil)
			}
			s.renderDocDependencyBanner(rxDocKey, doc, onApplyRxDoc)
			if strings.TrimSpace(doc) == "" {
				ui.Text(s.tr("正文还是空的。在底部切到「✦ 改写」，描述想要的内容即可生成。", "No text yet. Switch the composer to ✦ Rewrite and describe what you need.")).
					Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			}
			lensSt := aiLensExt(s)
			evSt := evidenceExt(s)
			ui.DynamicOn(func() string {
				armed := lensSt.armedLensID.Get() != ""
				depRev := evSt.depRev.Get()
				_, hasLights := s.activeDocDependencies(rxDocKey)
				return fmt.Sprintf("%t:%t:%d", armed, hasLights, depRev)
			}, func(_ string) {
				renderOpts := s.configureMarkdownReviewBlocks(opts, rxDocKey, ws.Title, doc, "", "", onApplyRxDoc)
				view = markdown.View(normalizeDigitLeadingInlineMath(doc), renderOpts)
				st.docViews[v.key] = view
				if anchor := st.pendingAnchor[v.key]; anchor != "" {
					delete(st.pendingAnchor, v.key)
					c.After(0, func() { view.ScrollToAnchor(anchor) })
				}
			})
		})
	})
}

func readexSelectedText(parts []ui.SelectedText) string {
	var b strings.Builder
	for _, p := range parts {
		r := []rune(p.Text)
		if p.Start < 0 || p.Start >= p.End || p.End > len(r) {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(string(r[p.Start:p.End]))
	}
	return strings.TrimSpace(b.String())
}

// readexAnchorBlock finds the heading block an anchor names, or -1.
func readexAnchorBlock(d *parser.Document, name string) int {
	var headings []string
	var blocks []int
	for i := 1; i < d.Len(); i++ {
		if d.Block(i).Kind == parser.Heading {
			headings = append(headings, parser.PlainText(d.Inlines(i)))
			blocks = append(blocks, i)
		}
	}
	if i := matchReadexHeading(headings, name); i >= 0 {
		return blocks[i]
	}
	return -1
}

// jumpToAnchor scrolls the text to the heading a <Callout> names, showing the
// reading pane first when it is folded away.
func (v *readexPane) jumpToAnchor(anchor string) {
	if strings.TrimSpace(anchor) == "" {
		return
	}
	if v.sc.compact && v.sc.get("rx.tab", readexTabRead) != readexTabRead {
		v.st.pendingAnchor[v.key] = anchor
		v.sc.set("rx.tab", readexTabRead)
		v.st.bumpWorkspaceRev()
		return
	}
	if !v.sc.compact && v.layout() == readex.LayoutLab {
		v.st.pendingAnchor[v.key] = anchor
		v.restoreSplit()
		return
	}
	if view := v.st.docViews[v.key]; view == nil || !view.ScrollToAnchor(anchor) {
		v.s.consoleToast(v.s.tr("正文中没有找到对应章节：", "No matching section: ") + anchor)
	}
}

// ==================== lab:// LINKS ====================

// findLabTab resolves the lab a link names: a tab ID, the <Lab id>, or a title.
func (v *readexPane) findLabTab(ref string) (readex.LabTab, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return v.activeTab()
	}
	for _, tb := range v.tabs {
		if strings.EqualFold(tb.ID, ref) || strings.EqualFold(uilab.Compile(tb.Source, false).ID, ref) {
			return tb, true
		}
	}
	key := readexHeadingKey(ref)
	for _, tb := range v.tabs {
		if key != "" && strings.Contains(readexHeadingKey(tb.Title), key) {
			return tb, true
		}
	}
	return readex.LabTab{}, false
}

// followLabLink does what a lab:// link in the text says: shows a lab, applies
// a preset or values, and keeps what it replaced for the restore bar.
func (v *readexPane) followLabLink(url string) {
	s, st := v.s, v.st
	link, ok := uilab.ParseLabLink(url)
	if !ok {
		s.consoleToast(s.tr("无法识别的实验链接：", "Unknown lab link: ") + url)
		return
	}
	tab, ok := v.findLabTab(link.LabID)
	if !ok {
		s.consoleToast(s.tr("没有找到链接指向的实验台", "The lab this link points to was not found"))
		return
	}
	if active, has := v.activeTab(); !has || active.ID != tab.ID {
		v.ws.ActiveLabID = tab.ID
		s.setReadexActiveLab(v.sc, v.ws, tab.ID)
	}
	switch {
	case !v.sc.compact && v.layout() == readex.LayoutReading:
		v.restoreSplit()
	case v.sc.compact && link.TabOnly:
		v.sc.set("rx.tab", readexTabLab)
		st.bumpWorkspaceRev()
	}
	if link.TabOnly {
		return
	}

	inst := s.readexLabInstance(v.ws.ID, tab)
	prev := map[string]uilab.Value{}
	applied := false
	if link.Preset != "" {
		if old, found := inst.ApplyPresetByName(link.Preset); found {
			applied = true
			maps.Copy(prev, old)
		}
	}
	if len(link.Values) > 0 {
		old, n := inst.ApplyLinkValues(link.Values)
		if n > 0 {
			applied = true
		}
		for name, val := range old {
			if _, seen := prev[name]; !seen { // the preset's old value is the older one
				prev[name] = val
			}
		}
	}
	if !applied {
		s.consoleToast(s.tr("当前实验台没有链接里的参数", "This lab has none of the link's parameters"))
		return
	}
	st.linkUndo[v.ws.ID] = readexLinkUndo{LabID: tab.ID, Prev: prev}
	st.bumpLabSignal(inst.Key, false)
	s.scheduleSaveWorkspaceLabValues(tab.ID, inst)
	st.bumpComposer()
}

// restoreLinkValues undoes the last lab:// link.
func (v *readexPane) restoreLinkValues() {
	s, st := v.s, v.st
	undo, ok := st.linkUndo[v.ws.ID]
	if !ok {
		return
	}
	delete(st.linkUndo, v.ws.ID)
	for _, tb := range v.tabs {
		if tb.ID == undo.LabID {
			inst := s.readexLabInstance(v.ws.ID, tb)
			inst.RestoreValues(undo.Prev)
			st.bumpLabSignal(inst.Key, false)
			s.scheduleSaveWorkspaceLabValues(tb.ID, inst)
			break
		}
	}
	st.bumpComposer()
}

// ==================== ASKING ABOUT A PASSAGE ====================

func (v *readexPane) openPopover(p readexPopover) {
	p.Scope = v.key
	v.s.setStr("rx:pop:in", nil, "")
	v.st.popoverSig.Set(&p)
}

func (v *readexPane) renderPopover(stageSize ui.Reader[ui.Size], railW *ui.Memo[float32]) {
	s, st := v.s, v.st
	scroll := v.docScroll()
	ui.DynamicOn(st.popoverSig.Get, func(p *readexPopover) {
		if p == nil || p.Scope != v.key {
			return
		}
		closePop := func() {
			if st.popoverSig.Peek() == p {
				st.popoverSig.Set(nil)
			}
		}
		draft := s.strSig("rx:pop:in", nil)
		submit := func() {
			q := draft.Peek()
			closePop()
			v.askPassage(*p, q)
		}
		c := ui.Current()
		ui.Shortcut(0, ui.KeyEscape, closePop)

		box := ui.Column().Key("rx-pop")
		size := box.Size()
		box.Style(
			style.Position(style.Absolute), style.ZIndex(30), style.Left(16),
			style.Width(func() float32 { return min(420, max(stageSize.Get().Width-railW.Get()-32, 240)) }),
			style.Top(func() float32 {
				return max(8, min(p.BelowY-scroll.Y()+6, stageSize.Get().Height-size.Get().Height-8))
			}),
			style.Padding(8, 10), style.Gap(7), style.Radius(14),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line), style.Shadow(theme.Elev3),
		)
		box.OnPressOutside(func() {
			if strings.TrimSpace(draft.Peek()) == "" {
				closePop()
			}
		})
		box.Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
				mark := "❝ "
				if p.Kind == readex.SourceFormula {
					mark = "∑ "
				}
				ui.Text(mark+truncateRunes(strings.ReplaceAll(p.Quote, "\n", " "), 64, "…")).Style(
					style.FontSize(11.5), style.TextColor(theme.Ink3), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
				)
				iconBtn("rx-pop-close", s.tr("关闭提问框", "Close"), iconClose, iconStyle{
					size: 22, iconPx: 11, fg: theme.Ink3, hover: theme.SurfaceHigh,
				}).OnClick(closePop)
			})
			ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
				s.bindInput("rx:pop:in", nil, nil).
					Placeholder(s.tr("针对此处提问，直接回车立即解释…", "Ask about this, or press Enter to explain it…")).
					OnSubmit(submit).
					OnTextKey(func(k ui.TextKey) bool {
						switch {
						case k.Key == ui.KeyEscape:
							closePop()
							return true
						case k.Key == ui.KeyC && k.Mods == ui.Cmd && k.Text() == "":
							// The box took the focus from the selection: copy still copies it.
							c.WriteClipboard(p.Quote)
							return true
						}
						return false
					}).
					Key("rx-pop-in").AutoFocus(ui.FocusOptions{PreventScroll: true}).
					Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
				ui.DynamicOn(func() bool { return strings.TrimSpace(draft.Get()) != "" }, func(typed bool) {
					label := s.tr("解释 ↵", "Explain ↵")
					if typed {
						label = s.tr("提问 ↵", "Ask ↵")
					}
					s.consolePrimaryBtn("rx-pop-send", label, submit)
				})
			})
		})
	})
}

// askPassage opens a card pinned to the passage. An empty question asks for an
// explanation.
func (v *readexPane) askPassage(p readexPopover, question string) {
	s := v.s
	question = strings.TrimSpace(question)
	spec := readexCardSpawnSpec{
		Title: truncateRunes(question, 30, "…"), SourceKind: p.Kind, QuoteText: p.Quote,
		Placement: readex.PlacementAnchored, AnchorY: float64(p.AnchorY),
		WirePrefix: v.labWireBlock(),
	}
	quoted := "> " + strings.ReplaceAll(p.Quote, "\n", "\n> ")
	switch {
	case p.Kind == readex.SourceFormula && question == "":
		spec.Title = s.tr("公式精解：", "Formula: ") + truncateRunes(p.Quote, 24, "…")
		spec.Question = fmt.Sprintf(s.tr("请逐步拆解并解释这条公式的物理/几何意义与每一项的含义：\n$$%s$$",
			"Explain step-by-step the meaning and derivation of each term in this formula:\n$$%s$$"), p.Quote)
	case p.Kind == readex.SourceFormula:
		spec.Question = fmt.Sprintf(s.tr("针对公式：\n$$%s$$\n\n%s", "About the formula:\n$$%s$$\n\n%s"), p.Quote, question)
	case question == "":
		spec.Title = truncateRunes(strings.ReplaceAll(p.Quote, "\n", " "), 28, "…")
		spec.Question = s.tr("请针对这段原文做深入解释与推导：\n", "Explain and derive this passage in detail:\n") + quoted
	default:
		spec.Question = s.tr("针对这段原文：\n", "About this passage:\n") + quoted + "\n\n" + question
	}
	s.showReadexCard(v.sc, s.spawnReadexFollowUpCard(v.ws, spec))
}

// labWireBlock is the active lab's current values, for the model only.
func (v *readexPane) labWireBlock() string {
	tab, ok := v.activeTab()
	if !ok {
		return ""
	}
	snap := v.s.readexLabInstance(v.ws.ID, tab).Snapshot()
	return uilab.FormatViewStateBlock([]uilab.LabStateSnapshot{snap}) + "\n\n"
}

// ==================== FOOTER: DOCKED CARDS + THE COMPOSER ====================

func (v *readexPane) renderFooter() {
	if !v.sc.compact {
		v.renderTray()
	}
	v.renderComposer()
}

func (v *readexPane) cardsPlaced(placement string) []readex.FollowUpCard {
	var out []readex.FollowUpCard
	for _, c := range v.cards {
		p := c.Placement
		if p != readex.PlacementAnchored && p != readex.PlacementFloating {
			p = readex.PlacementDocked
		}
		if p == placement {
			out = append(out, c)
		}
	}
	return out
}

// renderTray lists the docked cards, newest last, above the composer.
func (v *readexPane) renderTray() {
	docked := v.cardsPlaced(readex.PlacementDocked)
	if len(docked) == 0 {
		return
	}
	shown := docked
	if extra := len(docked) - 3; extra > 0 && !v.st.trayExpanded[v.key] {
		shown = docked[extra:]
	}
	toggle := func() {
		v.st.trayExpanded[v.key] = !v.st.trayExpanded[v.key]
		v.st.bumpWorkspaceRev()
	}
	ui.Row().Key("rx-tray").Style(
		style.Width(style.Fill), style.Padding(6, 14), style.Gap(6), style.Wrap(true),
		style.Align(style.Center), style.Background(theme.SurfaceLowest), style.NoShrink(true),
	).Children(func() {
		if n := len(docked) - len(shown); n > 0 {
			s := v.s
			s.consoleGhostBtn("rx-tray-more", fmt.Sprintf("+%d", n), toggle)
		} else if len(docked) > 3 {
			v.s.consoleGhostBtn("rx-tray-less", v.s.tr("收起", "Less"), toggle)
		}
		for _, card := range shown {
			v.renderCapsule(card, style.MaxWidth(200))
		}
	})
}

// renderComposer is the pane's one input: a question about the workspace, or,
// switched to 改写, an instruction to rewrite it.
func (v *readexPane) renderComposer() {
	s, st := v.s, v.st
	lk := curLook()
	inKey := "rx:composer:" + v.ws.ID
	tab, hasLab := v.activeTab()

	ui.Dynamic(func() {
		_ = st.composerSig.Get()
		rewrite := st.composerRewrite[v.key]
		submit := func() {
			txt := strings.TrimSpace(s.strSig(inKey, nil).Peek())
			if txt == "" {
				return
			}
			if !rewrite {
				s.setStr(inKey, nil, "")
				v.askWorkspace(txt)
				return
			}
			if s.dispatchReadexWorkspaceIteration(v.ws, v.tabs, txt, truncateRunes(txt, 60, "…"), false) {
				s.setStr(inKey, nil, "")
				st.composerRewrite[v.key] = false
				st.bumpComposer()
			}
		}
		bg, edge := theme.SurfaceLowest, theme.Line
		hint, send := s.tr("就本篇提问…", "Ask about this briefing…"), s.tr("发送 ↵", "Send ↵")
		if rewrite {
			bg, edge = theme.RunBg, theme.RunFg.Alpha(0.35)
			hint, send = s.tr("描述要如何修改正文或实验台，完成后原地刷新，可撤销…", "Say how to change the text or the lab; it updates here and can be undone…"), s.tr("开始改写 ↵", "Rewrite ↵")
		}

		ui.Column().Key("rx-composer").Style(
			style.Width(style.Fill), style.Padding(8, 14, 10, 14), style.Gap(6),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1, 0, 0, 0), style.BorderColor(lk.Divider), style.NoShrink(true),
		).Children(func() {
			if _, linked := st.linkUndo[v.ws.ID]; linked {
				ui.Row().Key("rx-link-undo").Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(s.tr("已应用文中实验参数", "Applied the parameters from the text")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
					s.consoleGhostBtn("rx-link-restore", s.tr("还原刚才参数", "Restore previous values"), v.restoreLinkValues)
					iconBtn("rx-link-keep", s.tr("保留当前参数", "Keep these values"), iconClose, iconStyle{
						size: 20, iconPx: 10, fg: theme.Ink3, hover: theme.SurfaceHigh,
					}).OnClick(func() {
						delete(st.linkUndo, v.ws.ID)
						st.bumpComposer()
					})
				})
			}
			ui.Row().Key("rx-composer-box").Style(
				style.Width(style.Fill), style.Padding(6, 8), style.Gap(8), style.Radius(18), style.Align(style.Center), style.Wrap(true),
				style.Background(bg), style.BorderWidth(1), style.BorderColor(edge),
			).Children(func() {
				mode := "ask"
				if rewrite {
					mode = "rewrite"
				}
				sgTabStrip("rx-composer-mode", []sgTab{
					{ID: "ask", Label: s.tr("追问", "Ask"), A11y: s.tr("追问模式", "Ask mode")},
					{ID: "rewrite", Label: s.tr("✦ 改写", "✦ Rewrite"), A11y: s.tr("改写模式", "Rewrite mode")},
				}, mode, false, func(id string) { v.focusComposer(id == "rewrite") })
				if hasLab && !rewrite {
					v.renderLabChip(tab)
				}
				in := s.bindInput(inKey, nil, nil).Placeholder(hint).OnSubmit(submit).
					Key("rx-composer-in").Style(style.Grow(1), style.Basis(160), style.MinWidth(140), s.consoleInputStyle())
				if st.composerFocus == v.key {
					st.composerFocus = ""
					in.AutoFocus(ui.FocusOptions{PreventScroll: true})
				}
				if rewrite {
					s.consoleGhostBtn("rx-composer-chat", s.tr("↗ 去会话", "↗ Open chat"), v.continueInChat)
				}
				s.consolePrimaryBtn("rx-composer-send", send, submit)
			})
		})
	})
}

// renderLabChip shows whether the question carries the lab's values. Its text
// follows the sliders without building the composer again.
func (v *readexPane) renderLabChip(tab readex.LabTab) {
	s, st := v.s, v.st
	accent := s.consoleAccent()
	inst := s.readexLabInstance(v.ws.ID, tab)
	sig := st.labSignal(inst.Key)
	ui.DynamicOn(func() bool {
		_, _ = sig.Get(), st.attachSig.Get()
		return st.labAttached(tab.ID, inst)
	}, func(on bool) {
		if !on {
			s.consoleGhostBtn("rx-lab-chip-add", s.tr("+ 附带实验参数", "+ Attach lab values"), func() {
				st.setLabAttach(tab.ID, readexLabAttachOn)
			})
			return
		}
		ui.Row().Key("rx-lab-chip").Style(
			style.Height(26), style.Padding(0, 4, 0, 9), style.Gap(4), style.Radius(999), style.Align(style.Center),
			style.Background(accent.Container), style.MaxWidth(240), style.MinWidth(0),
		).Children(func() {
			ui.Text(func() string {
				_ = sig.Get()
				return "🎛 " + truncateRunes(formatSnapshotSummary(inst.Snapshot()), 48, "…")
			}).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(accent.OnContainer), style.MinWidth(0), style.SingleLine(true))
			iconBtn("rx-lab-chip-off", s.tr("不附带实验参数", "Detach lab values"), iconClose, iconStyle{
				size: 18, iconPx: 10, fg: accent.OnContainer, hover: theme.SurfaceHigh,
			}).OnClick(func() { st.setLabAttach(tab.ID, readexLabAttachOff) })
		})
	})
}

// askWorkspace opens a docked card. Attached lab values are saved with it, so
// that they can be restored. Without the chip the model still gets the current
// values, unless the user took the chip off.
func (v *readexPane) askWorkspace(question string) {
	s, st := v.s, v.st
	spec := readexCardSpawnSpec{Question: question, SourceKind: readex.SourceGeneral, Placement: readex.PlacementDocked}
	if tab, ok := v.activeTab(); ok {
		inst := s.readexLabInstance(v.ws.ID, tab)
		if st.labAttached(tab.ID, inst) {
			spec = s.readexParamSpec(v.ws, tab, inst.Snapshot(), question)
		} else if st.labAttach[tab.ID] != readexLabAttachOff {
			spec.WirePrefix = v.labWireBlock()
		}
		st.setLabAttach(tab.ID, "")
	}
	s.showReadexCard(v.sc, s.spawnReadexFollowUpCard(v.ws, spec))
}

// continueInChat takes the rewrite to the chat thread, with the draft if any.
func (v *readexPane) continueInChat() {
	s, ws := v.s, v.ws
	inKey := "rx:composer:" + ws.ID
	if txt := strings.TrimSpace(s.strSig(inKey, nil).Peek()); txt != "" {
		if s.dispatchReadexWorkspaceIteration(ws, v.tabs, txt, truncateRunes(txt, 60, "…"), true) {
			s.setStr(inKey, nil, "")
			v.st.composerRewrite[v.key] = false
			v.st.bumpComposer()
		}
		return
	}
	hint := ""
	if _, hasSess := s.sessionProvenanceInfo(ws.BaseSessionID); !hasSess {
		hint = fmt.Sprintf("请对 Intelligent UI 精读空间「%s」（workspace_id=%s）进行修改升级：", ws.Title, ws.ID)
	}
	s.jumpToOriginSessionOrCreate(ws.BaseSessionID, "精读 · "+truncateRunes(ws.Title, 18, "…"), hint, func(newSID string) {
		if svc := s.ReadexService(); svc != nil {
			_, _ = svc.SetWorkspaceBaseSession(ws.ID, newSID, "")
		}
	})
}

// ==================== FOLLOW-UP CARDS: ANCHORED · DOCKED · FLOATING ====================

// focusReadexCard opens a card and folds the other open ones. Pinned cards and
// floating ones, which the user has placed, stay open.
func (s *Shell) focusReadexCard(wsID, cardID string) {
	svc := s.ReadexService()
	if svc == nil {
		return
	}
	cards, _ := svc.ListCards(wsID)
	for _, c := range cards {
		if c.ID != cardID && c.State == readex.CardOpen && !c.Pinned && c.Placement != readex.PlacementFloating {
			_, _ = svc.SetCardState(c.ID, readex.CardCollapsed)
		}
	}
	_, _ = svc.SetCardState(cardID, readex.CardOpen)
	s.readexState().bumpWorkspaceRev()
}

func (v *readexPane) setCardState(cardID, state string) {
	if svc := v.s.ReadexService(); svc != nil {
		_, _ = svc.SetCardState(cardID, state)
		v.st.bumpWorkspaceRev()
	}
}

// sendCardHome puts a floating card back beside its passage, or in the tray if
// it has none.
func (v *readexPane) sendCardHome(card readex.FollowUpCard) {
	svc := v.s.ReadexService()
	if svc == nil {
		return
	}
	home := readex.PlacementDocked
	if card.AnchorY > 0 || card.SourceKind == readex.SourceSelection || card.SourceKind == readex.SourceFormula {
		home = readex.PlacementAnchored
	}
	if _, err := svc.SetCardPlacement(card.ID, home, 0, 0, card.AnchorY); err != nil {
		v.s.consoleToast(err.Error())
	}
	v.st.setCardGeomXY(card.ID, 0, 0)
	v.st.bumpWorkspaceRev()
}

// dragCard lets handle move box, the card it belongs to, over both panes. The
// returned function reports whether the last press dragged, so that the click
// ending it is not taken as one. Already-floating cards update their reactive
// geometry signal directly and persist on release with 0 workspace rebuilds
// (preventing ScrollView/math/Lab tear-down flashes).
func (v *readexPane) dragCard(handle, box ui.Element, card readex.FollowUpCard) func() bool {
	st := v.st
	geomSig := st.ensureCardGeomSig(card)
	isFloating := card.Placement == readex.PlacementFloating
	var down, dragging, moved bool
	var start, origin ui.Point
	handle.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button != 0 {
				return
			}
			moved = false
			b, in := box.Bounds(), v.body.Bounds()
			down, dragging = true, false
			ox, oy := b.X-in.X, b.Y-in.Y
			if isFloating && (b.W == 0 || in.W == 0) {
				g := geomSig.Peek()
				ox, oy = g.X, g.Y
			}
			start, origin = ev.Window, ui.Point{X: ox, Y: oy}
		case ui.PointerMove:
			dx, dy := ev.Window.X-start.X, ev.Window.Y-start.Y
			if !down || !dragging && dx*dx+dy*dy <= readexDragMinDist2 {
				return
			}
			dragging, moved = true, true
			in := v.body.Bounds()
			nx := origin.X + dx
			ny := origin.Y + dy
			if in.W > 0 {
				nx = min(max(nx, 0), max(in.W-60, 0))
			} else {
				nx = max(nx, 0)
			}
			if in.H > 0 {
				ny = min(max(ny, 0), max(in.H-36, 0))
			} else {
				ny = max(ny, 0)
			}
			if isFloating {
				cur := geomSig.Peek()
				cur.X, cur.Y = nx, ny
				geomSig.Set(cur)
			} else {
				st.dragSig.Set(readexCardDrag{
					Gen: v.gen, CardID: card.ID,
					X: nx, Y: ny,
					DX: nx - origin.X, DY: ny - origin.Y,
				})
			}
		case ui.PointerRelease:
			if down && dragging {
				if isFloating {
					g := geomSig.Peek()
					if svc := v.s.ReadexService(); svc != nil {
						if updated, err := svc.SetCardPlacement(card.ID, readex.PlacementFloating, float64(g.X), float64(g.Y), card.AnchorY); err != nil {
							v.s.consoleToast(err.Error())
						} else {
							v.updateCachedCard(updated)
						}
					}
				} else {
					d := st.dragSig.Peek()
					st.setCardGeomXY(card.ID, d.X, d.Y)
					if svc := v.s.ReadexService(); svc != nil {
						if updated, err := svc.SetCardPlacement(card.ID, readex.PlacementFloating, float64(d.X), float64(d.Y), card.AnchorY); err != nil {
							v.s.consoleToast(err.Error())
						} else {
							v.updateCachedCard(updated)
						}
					}
					st.dragSig.Set(readexCardDrag{})
					st.bumpWorkspaceRev()
				}
			}
			down, dragging = false, false
		case ui.PointerCancel:
			if dragging {
				if isFloating {
					cur := geomSig.Peek()
					cur.X, cur.Y = origin.X, origin.Y
					geomSig.Set(cur)
				} else {
					st.dragSig.Set(readexCardDrag{})
				}
			}
			down, dragging = false, false
		}
	})
	return func() bool { return moved }
}

func (v *readexPane) cardLabel(card readex.FollowUpCard) string {
	return v.s.tr("追问卡：", "Question: ") + card.Title
}

// renderCardIcon is the leading icon of a card, or the activity orb while its
// session is at work on an answer.
func (v *readexPane) renderCardIcon(key string, card readex.FollowUpCard, px float32) {
	s := v.s
	still := func() {
		icon := lucide.MessageCircle()
		if card.SourceKind == readex.SourceFormula {
			icon = lucide.Sigma()
		} else if card.SnapshotID != "" {
			icon = lucide.SlidersHorizontal()
		}
		ui.Icon(icon).Style(style.FontSize(px), style.TextColor(s.consoleAccent().Primary), style.NoShrink(true))
	}
	if card.SessionID == "" {
		still()
		return
	}
	sig := v.st.cardSignal(card.SessionID)
	actSig := s.activitySig(card.SessionID)
	ui.DynamicOn(func() bool {
		_, _ = sig.Get(), actSig.Get()
		return s.isSessionActivelyRunning(card.SessionID)
	}, func(running bool) {
		if running {
			s.renderAgentActivityOrb(key+"-orb", card.SessionID, 16)
			return
		}
		still()
	})
}

// capsuleLook draws a resting card: its icon and title.
func (v *readexPane) capsuleLook(key string, card readex.FollowUpCard, extra ...style.Attr) ui.Element {
	lk := curLook()
	bg, edge := theme.SurfaceLowest, lk.TileBorder
	accent := v.s.consoleAccent()
	if card.State == readex.CardOpen {
		bg, edge = accent.Container, accent.Primary.Alpha(0.32)
	}
	return ui.Row().Key(key).Role(ui.RoleButton).Label(v.cardLabel(card)).Style(
		style.Height(32), style.Padding(0, 6, 0, 10), style.Radius(999), style.Gap(6),
		style.Align(style.Center), style.Background(bg),
		style.BorderWidth(1), style.BorderColor(edge), style.Shadow(theme.Elev1),
		style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		style.Of(extra...),
	).Children(func() {
		v.renderCardIcon(key, card, 12.5)
		ui.Text(card.Title).Style(
			style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink),
			style.Grow(1), style.MinWidth(0), style.SingleLine(true),
		).TooltipTruncated()
		iconBtn(key+"-close", v.s.tr("归档追问卡", "Archive card"), iconClose, iconStyle{
			size: 20, iconPx: 10, fg: theme.Ink3, hover: theme.SurfaceContainer,
		}).OnClick(func() { v.setCardState(card.ID, readex.CardArchived) })
	})
}

// renderCapsule is a resting card that opens on click and floats when dragged.
func (v *readexPane) renderCapsule(card readex.FollowUpCard, extra ...style.Attr) {
	el := v.capsuleLook("rx-capsule-"+card.ID, card, extra...)
	moved := v.dragCard(el, el, card)
	el.OnClick(func() {
		switch {
		case moved():
		case card.State == readex.CardOpen:
			v.setCardState(card.ID, readex.CardCollapsed)
		default:
			v.s.focusReadexCard(v.ws.ID, card.ID)
		}
	})
}

// anchoredByY are the anchored cards from the top of the text down.
func (v *readexPane) anchoredByY() []readex.FollowUpCard {
	cards := v.cardsPlaced(readex.PlacementAnchored)
	slices.SortStableFunc(cards, func(a, b readex.FollowUpCard) int { return cmp.Compare(a.AnchorY, b.AnchorY) })
	return cards
}

// renderAnchoredCards keeps each card level with its passage as the text
// scrolls: capsules in the margin, or numbered bubbles in the rail when the
// pane is too narrow for one.
func (v *readexPane) renderAnchoredCards(stageSz func() ui.Size, wide *ui.Memo[bool], railW *ui.Memo[float32]) {
	cards := v.anchoredByY()
	if len(cards) == 0 {
		return
	}
	scroll := v.docScroll()
	besideRail := style.Dynamic(func() style.Attr { return style.Right(railW.Get() + 4) })
	ui.DynamicOn(wide.Get, func(wide bool) {
		var resting []readex.FollowUpCard
		var tops []float32
		var numbers []int
		for i, c := range cards {
			if c.State != readex.CardOpen {
				resting, tops, numbers = append(resting, c), append(tops, float32(c.AnchorY)), append(numbers, i+1)
			}
		}
		gap := readexBubbleGap
		if wide {
			gap = readexCapsuleGap
		}
		for i, y := range readexCapsuleTops(tops, gap) {
			card := resting[i]
			at := style.Top(func() float32 { return y - scroll.Y() })
			if wide {
				v.renderCapsule(card, style.Position(style.Absolute), style.ZIndex(12), besideRail, style.Width(readexCapsuleW), at)
				continue
			}
			v.renderBubble(card, numbers[i], railW, at)
		}
	})
	for _, card := range cards {
		if card.State != readex.CardOpen {
			continue
		}
		card := card
		geomSig := v.st.ensureCardGeomSig(card)
		var box ui.Element
		boxH := ui.NewSignal(float32(0))
		box = v.renderOpenCard(card, func() float32 { return min(285, max(stageSz().Height-190, 90)) }, stageSz,
			style.Position(style.Absolute), style.ZIndex(20), besideRail,
			style.Dynamic(func() style.Attr {
				g := geomSig.Get()
				ssz := stageSz()
				availW := max(ssz.Width-railW.Get()-16, 220)
				w := min(float32(392), availW)
				if g.W >= 220 {
					w = min(max(g.W, 220), min(readexCardMaxW, availW))
				}
				if g.H > 0 {
					maxH := max(ssz.Height-16, readexCardMinH)
					return style.Of(style.Width(w), style.Height(min(max(g.H, readexCardMinH), maxH)))
				}
				return style.Width(w)
			}),
			style.Top(func() float32 {
				return readexOpenCardTop(float32(card.AnchorY)-scroll.Y(), boxH.Get(), stageSz().Height)
			}),
		)
		got := box.Size()
		ui.Watch(func() float32 { return got.Get().Height }, func(h, _ float32) { boxH.Set(h) })
	}
}

// readexOpenCardTop keeps an open card whole while its passage is in view, and
// lets it leave with the passage. y is the passage's place in the stage.
func readexOpenCardTop(y, h, stageH float32) float32 {
	limit := max(stageH-h-8, 8)
	switch {
	case y <= limit:
		return y
	case y <= stageH:
		return limit
	}
	return limit + y - stageH
}

// renderBubble is a resting card in the rail, clear of the ticks at its edge.
func (v *readexPane) renderBubble(card readex.FollowUpCard, number int, railW *ui.Memo[float32], at style.Attr) {
	accent := v.s.consoleAccent()
	el := ui.Box().Key("rx-bubble-"+card.ID).Role(ui.RoleButton).Label(v.cardLabel(card)).Tooltip(card.Title).Style(
		style.Position(style.Absolute), style.ZIndex(12), at,
		style.Dynamic(func() style.Attr { return style.Right(max(railW.Get()-23, 0)) }),
		style.Width(22), style.Height(22), style.Radius(11), style.Align(style.Center), style.Justify(style.Center),
		style.Background(accent.Container), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
	).Children(func() {
		ui.Text(strconv.Itoa(number)).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(accent.OnContainer))
	})
	moved := v.dragCard(el, el, card)
	el.OnClick(func() {
		if !moved() {
			v.s.focusReadexCard(v.ws.ID, card.ID)
		}
	})
}

// renderRail is the strip right of the text: a map of the whole document with
// a tick per anchored card, per floating card that has a passage, and per
// callout showing in the lab.
func (v *readexPane) renderRail(size ui.Reader[ui.Size], railW *ui.Memo[float32]) {
	s, scroll := v.s, v.docScroll()
	accent := s.consoleAccent()
	contentH := func() float32 { return max(scroll.MaxY()+size.Get().Height, 1) }
	tick := func(key, label string, col style.Color, frac func() float32, onClick func()) {
		ui.Row().Key(key).Role(ui.RoleButton).Label(label).Tooltip(label).Style(
			style.Position(style.Absolute), style.Right(0), style.Width(9), style.Height(9),
			style.Align(style.Center), style.Justify(style.End), style.Cursor(style.CursorPointer),
			style.Top(func() float32 {
				h := size.Get().Height
				return max(0, min(frac()*h, h-9))
			}),
		).Children(func() {
			ui.Box().Style(style.Width(7), style.Height(3), style.Radius(2), style.Background(col))
		}).OnClick(onClick)
	}
	ui.Box().Key("rx-rail").Style(
		style.Width(railW.Get), style.Height(style.Fill), style.NoShrink(true), style.Position(style.Relative),
	).Children(func() {
		for _, card := range v.cards {
			floating := card.Placement == readex.PlacementFloating
			if !floating && card.Placement != readex.PlacementAnchored || floating && card.AnchorY <= 0 {
				continue
			}
			col, label := accent.Primary, s.tr("跳到追问：", "Go to question: ")+card.Title
			if floating {
				col, label = theme.Ink3, s.tr("收回到原文旁：", "Back beside its passage: ")+card.Title
			}
			tick("rx-tick-"+card.ID, label, col, func() float32 { return float32(card.AnchorY) / contentH() }, func() {
				scroll.ScrollTo(0, max(float32(card.AnchorY)-72, 0), ui.Smooth)
				if floating {
					v.sendCardHome(card)
				}
				s.focusReadexCard(v.ws.ID, card.ID)
			})
		}

		tab, ok := v.activeTab()
		if !ok {
			return
		}
		inst := s.readexLabInstance(v.ws.ID, tab)
		sig := v.st.labSignal(inst.Key)
		doc := readexDocBody(v.ws)
		ui.DynamicOn(func() string {
			_ = sig.Get()
			return strings.Join(inst.ActiveCalloutAnchors(), "\n")
		}, func(joined string) {
			seen := map[string]bool{}
			for _, anchor := range strings.Split(joined, "\n") {
				frac, found := readexHeadingFraction(doc, anchor)
				if !found || seen[anchor] {
					continue
				}
				seen[anchor] = true
				tick("rx-tick-callout-"+anchor, s.tr("实验提示对应章节：", "Section for the lab's callout: ")+anchor, theme.OkFg,
					func() float32 { return frac }, func() { v.jumpToAnchor(anchor) })
			}
		})
	})
}

// renderDockedOpenCard shows the open docked card over the bottom of stage,
// right above the tray and the composer. railW is the rail's width in it.
func (v *readexPane) renderDockedOpenCard(stage ui.Element, railW func() float32) {
	stageSz := v.measuredSize("dock-stage", stage, ui.Size{Width: 720, Height: 760})
	for i, card := range v.cardsPlaced(readex.PlacementDocked) {
		if card.State != readex.CardOpen {
			continue
		}
		card := card
		geomSig := v.st.ensureCardGeomSig(card)
		v.renderOpenCard(card, func() float32 { return max(stageSz().Height*0.58-150, 90) }, stageSz,
			style.Position(style.Absolute), style.ZIndex(22+i), style.Bottom(8), style.Left(14),
			style.Dynamic(func() style.Attr {
				g := geomSig.Get()
				ssz := stageSz()
				availW := max(ssz.Width-railW()-28, 220)
				w := min(float32(560), availW)
				if g.W >= 220 {
					w = min(max(g.W, 220), min(readexCardMaxW, availW))
				}
				if g.H > 0 {
					maxH := max(ssz.Height-16, readexCardMinH)
					return style.Of(style.Width(w), style.Height(min(max(g.H, readexCardMinH), maxH)))
				}
				return style.Width(w)
			}),
		)
	}
}

// renderFloatingCards draws the cards the user placed, over both panes, and
// the ghost of a capsule being pulled out.
func (v *readexPane) renderFloatingCards() {
	st := v.st
	bodySz := v.measuredSize("body", v.body, ui.Size{Width: 1200, Height: 780})
	place := func(card readex.FollowUpCard) style.Attr {
		geomSig := st.ensureCardGeomSig(card)
		return style.Of(
			style.Position(style.Absolute), style.ZIndex(40),
			style.Dynamic(func() style.Attr {
				g := geomSig.Get()
				x, y := g.X, g.Y
				if d := st.dragSig.Get(); d.Gen == v.gen && d.CardID == card.ID {
					x, y = d.X, d.Y
				}
				if sz := bodySz(); sz.Width > 0 { // the window may be smaller than when it was placed
					x, y = min(x, max(sz.Width-60, 0)), min(y, max(sz.Height-36, 0))
				}
				return style.Of(style.Left(max(x, 0)), style.Top(max(y, 0)))
			}),
		)
	}
	for _, card := range v.cardsPlaced(readex.PlacementFloating) {
		card := card
		if card.State == readex.CardOpen {
			geomSig := st.ensureCardGeomSig(card)
			v.renderOpenCard(card,
				func() float32 { return min(360, max(bodySz().Height-175, 120)) },
				bodySz,
				place(card),
				style.Dynamic(func() style.Attr {
					g := geomSig.Get()
					bsz := bodySz()
					maxW := max(bsz.Width-16, readexCardMinW)
					w := g.W
					if w < readexCardMinW {
						w = readexCardDefaultW
					}
					w = min(w, min(readexCardMaxW, maxW))
					if g.H > 0 {
						maxH := max(bsz.Height-16, readexCardMinH)
						return style.Of(style.Width(w), style.Height(min(max(g.H, readexCardMinH), maxH)))
					}
					return style.Width(w)
				}),
			)
		} else {
			v.renderCapsule(card, place(card), style.MaxWidth(220))
		}
	}
	ui.DynamicOn(func() string {
		if d := st.dragSig.Get(); d.Gen == v.gen {
			return d.CardID
		}
		return ""
	}, func(id string) {
		for _, card := range v.cards {
			if card.ID == id && card.Placement != readex.PlacementFloating && card.State != readex.CardOpen {
				v.capsuleLook("rx-ghost-"+card.ID, card, place(card), style.MaxWidth(220), style.Opacity(0.92)).IgnoreInput(true)
			}
		}
	})
}

// renderOpenCard is an expanded card. bodyMaxH bounds its messages until the
// user stretches the card's height via its edge or corner resize handles.
func (v *readexPane) renderOpenCard(card readex.FollowUpCard, bodyMaxH func() float32, stageSz func() ui.Size, place ...style.Attr) ui.Element {
	s, st := v.s, v.st
	lk := curLook()
	accent := s.consoleAccent()
	floating := card.Placement == readex.PlacementFloating
	geomSig := st.ensureCardGeomSig(card)

	box := ui.Column().Key("rx-fcard-open-"+card.ID).Style(
		style.Radius(16), style.Overflow(style.Clip),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(accent.Primary.Alpha(0.32)),
		style.Shadow(theme.Elev3), style.Of(place...),
	)
	if !floating {
		// When an open anchored/docked card is dragged out into floating, glide
		// the full open card smoothly under the pointer instead of freezing it.
		box.Style(ui.LivePose(func() style.Transform {
			if d := st.dragSig.Get(); d.Gen == v.gen && d.CardID == card.ID {
				return style.Transform{X: d.DX, Y: d.DY}
			}
			return style.Transform{}
		}))
	}
	box.Children(func() {
		btn := func(key, label string, icon *ui.SVG, fg style.Color, onClick func()) {
			iconBtn(key+card.ID, label, icon, iconStyle{size: 24, iconPx: 12, fg: fg, hover: theme.SurfaceHigh}).OnClick(onClick)
		}
		head := ui.Row().Key("rx-fc-head-"+card.ID).Style(
			style.Width(style.Fill), style.Padding(7, 10), style.Gap(4), style.NoShrink(true),
			style.Align(style.Center), style.Background(theme.SurfaceLow), style.Cursor(style.CursorGrab),
			style.BorderWidth(0, 0, 1, 0), style.BorderColor(lk.Divider),
		).Children(func() {
			v.renderCardIcon("rx-fc-head-"+card.ID, card, 13)
			ui.Text(card.Title).Style(
				style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
				style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			).TooltipTruncated()
			if floating {
				btn("rx-fc-home-", s.tr("收回原处", "Put back"), lucide.ArrowDownLeft(), theme.Ink3, func() { v.sendCardHome(card) })
			} else {
				pinFg := theme.Ink3
				if card.Pinned {
					pinFg = accent.Primary
				}
				btn("rx-fc-pin-", s.tr("固定展开", "Pin open"), lucide.Pin(), pinFg, func() {
					if svc := s.ReadexService(); svc != nil {
						_, _ = svc.SetCardPinned(card.ID, !card.Pinned)
						st.bumpWorkspaceRev()
					}
				})
			}
			if card.SessionID != "" {
				btn("rx-fc-quote-", s.tr("引用回主对话", "Quote to main chat"), lucide.CornerUpLeft(), theme.Ink3, func() {
					s.QuoteSideTaskToParent(card.SessionID, "")
					s.consoleToast(s.tr("已将该追问卡结论引用至主对话输入框", "Quoted card insight to main chat composer"))
				})
			}
			s.spatialPeelBtn("rx-fc-peel-"+card.ID, readexQASurfaceID(v.ws, card))
			btn("rx-fc-min-", s.tr("折叠为胶囊", "Collapse card"), lucide.Minus(), theme.Ink3, func() { v.setCardState(card.ID, readex.CardCollapsed) })
			btn("rx-fc-arch-", s.tr("关闭卡片", "Archive card"), iconClose, theme.Ink3, func() { v.setCardState(card.ID, readex.CardArchived) })
		})
		if floating {
			head.OnPointer(func(ev ui.PointerEvent) {
				if ev.Kind == ui.PointerPress && ev.Button == 0 && ev.Clicks == 2 {
					v.sendCardHome(card)
				}
			})
		}
		v.dragCard(head, box, card)

		s.renderReadexCardAnchor(v.ws, v.tabs, card, v.sc)

		ui.ScrollView().Key("rx-fc-sv-"+card.ID).TrackScroll(s.consoleScrollState(v.sc.scrollKey("rx-card:"+card.ID))).Style(
			style.Width(style.Fill), style.MinHeight(64),
			style.Dynamic(func() style.Attr {
				if geomSig.Get().H > 0 {
					return style.Of(style.Grow(1), style.MinHeight(64))
				}
				return style.MaxHeight(bodyMaxH())
			}),
		).Children(func() {
			sig := st.cardSignal(card.SessionID)
			ui.Dynamic(func() {
				_ = sig.Get()
				s.renderReadexCardMessages(card)
			})
		})
		s.renderReadexCardActions(v.ws, v.tabs, card)
		s.renderReadexCardComposer(card)
		v.attachOpenCardResizeHandles(box, card, geomSig, stageSz)
	})
	return box
}

// attachOpenCardResizeHandles mounts 120Hz zero-rebuild edge and corner resize
// zones (plus a subtle bottom-right diagonal resize grip; double-click resets
// auto-fit dimensions) on an open FollowUpCard.
func (v *readexPane) attachOpenCardResizeHandles(box ui.Element, card readex.FollowUpCard, geomSig *ui.Signal[readexCardGeom], stageSz func() ui.Size) {
	floating := card.Placement == readex.PlacementFloating
	anchored := card.Placement == readex.PlacementAnchored
	docked := card.Placement == readex.PlacementDocked

	bindHandle := func(key string, dirX, dirY int, cursor style.CursorShape, pos style.Attr, drawGrip bool) {
		var down, resizing bool
		var startPt ui.Point
		var startG readexCardGeom
		h := ui.Box().Key("rx-fc-rsz-" + key + "-" + card.ID).Style(
			style.Position(style.Absolute), style.Cursor(cursor), pos,
		)
		if drawGrip {
			h.Role(ui.RoleButton).Label(v.s.tr("调整卡片尺寸", "Resize card"))
			h.Tooltip(v.s.tr("拖动调整卡片尺寸，双击恢复默认大小", "Drag to resize card, double-click to reset size"))
			h.Draw(func(p *ui.Painter, r ui.Rect) {
				col := theme.Ink3.Alpha(0.46)
				var grip ui.Path
				grip.Cap(ui.RoundCap)
				// Two clean diagonal grip strokes tucked into the rounded bottom-right corner.
				grip.MoveTo(r.X+r.W-4.5, r.Y+r.H-9.5).LineTo(r.X+r.W-9.5, r.Y+r.H-4.5)
				grip.MoveTo(r.X+r.W-3.5, r.Y+r.H-6.0).LineTo(r.X+r.W-6.0, r.Y+r.H-3.5)
				p.StrokePath(&grip, 1.35, col)
			})
		}
		h.OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				if ev.Button != 0 {
					return
				}
				if drawGrip && ev.Clicks == 2 {
					cur := geomSig.Peek()
					cur.W, cur.H = 0, 0
					geomSig.Set(cur)
					if svc := v.s.ReadexService(); svc != nil {
						if updated, err := svc.SetCardSize(card.ID, 0, 0); err == nil {
							v.updateCachedCard(updated)
						}
					}
					return
				}
				b, in := box.Bounds(), v.body.Bounds()
				cur := geomSig.Peek()
				startG = cur
				if floating {
					if b.W > 0 && in.W > 0 {
						startG.X, startG.Y = b.X-in.X, b.Y-in.Y
					}
				}
				if b.W > 0 {
					startG.W = b.W
				} else if startG.W < readexCardMinW {
					startG.W = readexCardDefaultW
				}
				if b.H > 0 {
					startG.H = b.H
				} else if startG.H < readexCardMinH {
					startG.H = 320
				}
				down, resizing = true, false
				startPt = ev.Window
			case ui.PointerMove:
				if !down {
					return
				}
				dx, dy := ev.Window.X-startPt.X, ev.Window.Y-startPt.Y
				if !resizing && dx*dx+dy*dy <= 4 {
					return
				}
				resizing = true
				ssz := stageSz()
				maxW := min(readexCardMaxW, max(ssz.Width-20, readexCardMinW))
				maxH := max(ssz.Height-20, readexCardMinH)

				next := geomSig.Peek()
				if dirX != 0 {
					rawW := startG.W + float32(dirX)*dx
					nw := min(max(rawW, readexCardMinW), maxW)
					if floating && dirX < 0 {
						nx := startG.X + (startG.W - nw)
						if nx < 0 {
							nw = min(startG.X+startG.W, maxW)
							nx = 0
						}
						next.X = nx
					}
					next.W = nw
				}
				if dirY != 0 {
					rawH := startG.H + float32(dirY)*dy
					nh := min(max(rawH, readexCardMinH), maxH)
					if floating && dirY < 0 {
						ny := startG.Y + (startG.H - nh)
						if ny < 0 {
							nh = min(startG.Y+startG.H, maxH)
							ny = 0
						}
						next.Y = ny
					}
					next.H = nh
				}
				geomSig.Set(next)
			case ui.PointerRelease:
				if down && resizing {
					g := geomSig.Peek()
					if svc := v.s.ReadexService(); svc != nil {
						var (
							updated readex.FollowUpCard
							err     error
						)
						if floating {
							updated, err = svc.SetCardBounds(card.ID, float64(g.X), float64(g.Y), float64(g.W), float64(g.H))
						} else {
							updated, err = svc.SetCardSize(card.ID, float64(g.W), float64(g.H))
						}
						if err != nil {
							v.s.consoleToast(err.Error())
						} else {
							v.updateCachedCard(updated)
						}
					}
				}
				down, resizing = false, false
			case ui.PointerCancel:
				if resizing {
					geomSig.Set(startG)
				}
				down, resizing = false, false
			}
		})
	}

	const edge = float32(5)
	const corner = float32(13)
	switch {
	case floating:
		bindHandle("n", 0, -1, style.CursorResizeNS, style.Of(style.Top(0), style.Left(corner), style.Right(corner), style.Height(edge), style.ZIndex(5)), false)
		bindHandle("s", 0, 1, style.CursorResizeNS, style.Of(style.Bottom(0), style.Left(corner), style.Right(corner), style.Height(edge), style.ZIndex(5)), false)
		bindHandle("w", -1, 0, style.CursorResizeEW, style.Of(style.Left(0), style.Top(corner), style.Bottom(corner), style.Width(edge), style.ZIndex(5)), false)
		bindHandle("e", 1, 0, style.CursorResizeEW, style.Of(style.Right(0), style.Top(corner), style.Bottom(corner), style.Width(edge), style.ZIndex(5)), false)
		bindHandle("nw", -1, -1, style.CursorResizeNWSE, style.Of(style.Top(0), style.Left(0), style.Width(corner), style.Height(corner), style.ZIndex(6)), false)
		bindHandle("ne", 1, -1, style.CursorResizeNESW, style.Of(style.Top(0), style.Right(0), style.Width(corner), style.Height(corner), style.ZIndex(6)), false)
		bindHandle("sw", -1, 1, style.CursorResizeNESW, style.Of(style.Bottom(0), style.Left(0), style.Width(corner), style.Height(corner), style.ZIndex(6)), false)
		bindHandle("se", 1, 1, style.CursorResizeNWSE, style.Of(style.Bottom(0), style.Right(0), style.Width(corner), style.Height(corner), style.ZIndex(6)), true)
	case anchored:
		// Right-anchored card: left edge & bottom-left corner widen leftward; bottom & bottom-right stretch downward.
		bindHandle("w", -1, 0, style.CursorResizeEW, style.Of(style.Left(0), style.Top(corner), style.Bottom(corner), style.Width(edge), style.ZIndex(5)), false)
		bindHandle("s", 0, 1, style.CursorResizeNS, style.Of(style.Bottom(0), style.Left(corner), style.Right(corner), style.Height(edge), style.ZIndex(5)), false)
		bindHandle("sw", -1, 1, style.CursorResizeNESW, style.Of(style.Bottom(0), style.Left(0), style.Width(corner), style.Height(corner), style.ZIndex(6)), false)
		bindHandle("se", 0, 1, style.CursorResizeNS, style.Of(style.Bottom(0), style.Right(0), style.Width(corner), style.Height(corner), style.ZIndex(6)), true)
	case docked:
		// Bottom-left docked card: right edge, top edge, top-right & bottom-right corners resize smoothly.
		bindHandle("n", 0, -1, style.CursorResizeNS, style.Of(style.Top(0), style.Left(corner), style.Right(corner), style.Height(edge), style.ZIndex(5)), false)
		bindHandle("e", 1, 0, style.CursorResizeEW, style.Of(style.Right(0), style.Top(corner), style.Bottom(corner), style.Width(edge), style.ZIndex(5)), false)
		bindHandle("ne", 1, -1, style.CursorResizeNESW, style.Of(style.Top(0), style.Right(0), style.Width(corner), style.Height(corner), style.ZIndex(6)), false)
		bindHandle("se", 1, 0, style.CursorResizeEW, style.Of(style.Bottom(0), style.Right(0), style.Width(corner), style.Height(corner), style.ZIndex(6)), true)
	}
}

// readexCardReply is the last finished answer of a card, "" before the first.
func (s *Shell) readexCardReply(card readex.FollowUpCard) string {
	cst := s.sess.cache[card.SessionID]
	if cst == nil {
		return ""
	}
	for i := len(cst.msgs) - 1; i >= 0; i-- {
		if m := cst.msgs[i]; m != nil && m.role == roleAgent && m.done && !m.provisional && strings.TrimSpace(m.text) != "" {
			return strings.TrimSpace(m.text)
		}
	}
	return ""
}

// renderReadexCardActions takes what a card found back into the workspace.
func (s *Shell) renderReadexCardActions(ws readex.Workspace, tabs []readex.LabTab, card readex.FollowUpCard) {
	sig := s.readexState().cardSignal(card.SessionID)
	ui.DynamicOn(func() bool {
		_ = sig.Get()
		return s.readexCardReply(card) != ""
	}, func(answered bool) {
		if !answered {
			return
		}
		ui.Row().Key("rx-fc-actions-"+card.ID).Style(
			style.Width(style.Fill), style.Padding(4, 10), style.Gap(6), style.Align(style.Center), style.NoShrink(true),
		).Children(func() {
			if card.WrittenIn {
				s.consolePill(s.tr("✓ 已并入", "✓ Merged"), theme.OkBg, theme.OkFg)
			} else {
				s.consoleGhostBtn("rx-fc-fold-"+card.ID, s.tr("✦ 并入本篇", "✦ Merge into text"), func() { s.foldReadexCard(ws, tabs, card) })
			}
			if card.SnapshotID != "" {
				s.consoleGhostBtn("rx-fc-preset-"+card.ID, s.tr("存为预设", "Save as preset"), func() { s.saveReadexCardPreset(ws, tabs, card) })
			}
		})
	})
}

// foldReadexCard asks for a rewrite that works a card's answer into the text.
func (s *Shell) foldReadexCard(ws readex.Workspace, tabs []readex.LabTab, card readex.FollowUpCard) {
	reply := s.readexCardReply(card)
	svc := s.ReadexService()
	if reply == "" || svc == nil {
		return
	}
	var b strings.Builder
	b.WriteString("请把下面这次追问得到的结论自然地并入精读正文（必要时同步调整 `<Lab>`），放到最相关的小节，保持原有结构与文风，不要写成问答记录。\n")
	if card.SectionHeading != "" {
		fmt.Fprintf(&b, "所在小节：%s\n", card.SectionHeading)
	}
	if card.QuoteText != "" {
		fmt.Fprintf(&b, "追问对象：%s\n", card.QuoteText)
	}
	fmt.Fprintf(&b, "追问：%s\n结论：\n%s", card.Title, truncateRunes(reply, 6000, "\n…"))
	if !s.dispatchReadexWorkspaceIteration(ws, tabs, b.String(), s.tr("并入追问：", "Merge: ")+card.Title, false) {
		return
	}
	if _, err := svc.SetCardWrittenIn(card.ID, true); err != nil {
		s.consoleToast(err.Error())
	}
	s.readexState().bumpWorkspaceRev()
}

// saveReadexCardPreset adds the values a card was asked at to its lab.
func (s *Shell) saveReadexCardPreset(ws readex.Workspace, tabs []readex.LabTab, card readex.FollowUpCard) {
	svc := s.ReadexService()
	if svc == nil {
		return
	}
	fail := func(err error) {
		s.consoleToast(s.tr("无法存为预设：", "Could not save the preset: ") + err.Error())
	}
	snap, err := svc.GetSnapshot(card.SnapshotID)
	if err != nil {
		fail(err)
		return
	}
	labID := snap.LabID
	if labID == "" {
		labID = ws.ActiveLabID
	}
	vals, err := snap.Values()
	if err != nil {
		fail(err)
		return
	}
	preset := readexSnapshotPreset(truncateRunes(card.Title, 14, "…"), vals)
	if preset == "" {
		s.consoleToast(s.tr("这张卡没有可存为预设的参数", "This card has no values to save"))
		return
	}
	// The revision saves the sliders first, so the tab read after it is current.
	if err := s.saveReadexRevision(ws, tabs, s.tr("存为预设：", "Save preset: ")+card.Title); err != nil {
		fail(err)
		return
	}
	tab, err := svc.GetLabTab(labID)
	if err != nil {
		fail(err)
		return
	}
	tab.Source = insertReadexPreset(tab.Source, preset)
	if _, err := svc.UpsertLabTab(tab); err != nil {
		fail(err)
		return
	}
	s.consoleToast(s.tr("已存为预设：", "Saved preset: ") + snap.Summary)
	s.readexState().bumpWorkspaceRev()
}

// ==================== SPAWNING CARDS & FORKED CHILD SESSIONS ====================

type readexCardSpawnSpec struct {
	Title          string
	Question       string
	SourceKind     string
	QuoteText      string
	SectionHeading string
	SnapshotID     string
	WirePrefix     string
	Placement      string  // "" docks it
	AnchorY        float64 // top of the passage, for PlacementAnchored
}

// readexParamSpec is a question about a lab at the values of snap, which are
// saved so that the card can restore them.
func (s *Shell) readexParamSpec(ws readex.Workspace, tab readex.LabTab, snap uilab.LabStateSnapshot, question string) readexCardSpawnSpec {
	vals := make(map[string]uilab.Value, len(snap.Controls))
	for _, c := range snap.Controls {
		vals[c.Name] = c.Value
	}
	summary := formatSnapshotSummary(snap)
	spec := readexCardSpawnSpec{
		Title:      truncateRunes(question, 30, "…"),
		Question:   question,
		SourceKind: readex.SourceParams,
		QuoteText:  summary,
		WirePrefix: uilab.FormatViewStateBlock([]uilab.LabStateSnapshot{snap}) + "\n\n",
		Placement:  readex.PlacementDocked,
	}
	if svc := s.ReadexService(); svc != nil {
		if saved, err := svc.CreateSnapshot(readex.Snapshot{
			WorkspaceID: ws.ID,
			LabID:       tab.ID,
			LabTitle:    tab.Title,
			ValuesJSON:  encodeLabValuesJSON(vals),
			Summary:     summary,
		}); err == nil {
			spec.SnapshotID = saved.ID
		}
	}
	return spec
}

// spawnReadexParamCard asks about a lab at its current values. It returns the
// new card's ID, "" on failure.
func (s *Shell) spawnReadexParamCard(ws readex.Workspace, tab readex.LabTab, snap uilab.LabStateSnapshot, question string) string {
	return s.spawnReadexFollowUpCard(ws, s.readexParamSpec(ws, tab, snap, question))
}

func (s *Shell) spawnReadexFollowUpCard(ws readex.Workspace, spec readexCardSpawnSpec) string {
	svc := s.ReadexService()
	if svc == nil {
		return ""
	}
	title := strings.TrimSpace(spec.Title)
	if title == "" {
		title = truncateRunes(strings.TrimSpace(spec.Question), 32, "…")
	}
	if title == "" {
		title = s.tr("精读支线追问", "Readex Follow-Up")
	}
	if spec.Placement == "" {
		spec.Placement = readex.PlacementDocked
	}

	// The passage finds its section; other questions are matched by their words.
	about := spec.QuoteText
	if spec.SourceKind != readex.SourceSelection && spec.SourceKind != readex.SourceFormula {
		about = spec.Question
	}
	heading, excerpt := readex.ExtractSectionContext(ws.DocMarkdown, about, 3200)
	if spec.SectionHeading == "" {
		spec.SectionHeading = heading
	}
	if strings.TrimSpace(excerpt) == "" {
		excerpt = truncateRunes(ws.DocMarkdown, 2400, "\n…")
	}

	parentID := strings.TrimSpace(ws.BaseSessionID)
	fromEntryID := strings.TrimSpace(ws.BaseEntryID)
	if parentID == "" || s.sessionByID(parentID) == nil {
		parentID = s.activeSessID()
		fromEntryID = ""
	}
	childRec, err := s.forkChildSession(childForkSpec{
		ParentID:          parentID,
		FromEntryID:       fromEntryID,
		Title:             title,
		Surface:           "readex",
		ReadexWorkspaceID: ws.ID,
	})
	var childSessID string
	if err == nil && childRec != nil {
		childSessID = childRec.ID
		s.registerLiveReadexCardRuntime(childSessID)
	}

	card, err := svc.CreateCard(readex.FollowUpCard{
		WorkspaceID:    ws.ID,
		SessionID:      childSessID,
		Title:          title,
		SourceKind:     spec.SourceKind,
		QuoteText:      spec.QuoteText,
		SectionHeading: spec.SectionHeading,
		SnapshotID:     spec.SnapshotID,
		State:          readex.CardOpen,
		Placement:      spec.Placement,
		AnchorY:        spec.AnchorY,
	})
	if err != nil {
		s.consoleToast(err.Error())
		return ""
	}
	if card.Placement != spec.Placement || card.AnchorY != spec.AnchorY {
		_, _ = svc.SetCardPlacement(card.ID, spec.Placement, 0, 0, spec.AnchorY)
	}
	s.focusReadexCard(ws.ID, card.ID)

	if childSessID != "" && strings.TrimSpace(spec.Question) != "" {
		docCtx := ""
		if strings.TrimSpace(excerpt) != "" {
			docCtx = "[context]\nReadex Document: " + ws.Title + "\n"
			if spec.SectionHeading != "" {
				docCtx += "Section: " + spec.SectionHeading + "\n"
			}
			docCtx += excerpt + "\n[/context]\n\n"
		}
		s.sendReadexCardTurn(childSessID, spec.Question, docCtx+spec.WirePrefix)
	}
	return card.ID
}

func (s *Shell) sendReadexCardTurn(sideID, displayQuestion, wireExtraPrefix string) {
	displayQuestion = strings.TrimSpace(displayQuestion)
	if displayQuestion == "" || sideID == "" {
		return
	}
	rec := s.sessionByID(sideID)
	if rec == nil {
		return
	}
	s.registerLiveReadexCardRuntime(sideID)
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	cst := s.sess.cache[sideID]
	if cst == nil {
		cst = &cachedChatState{}
		s.sess.cache[sideID] = cst
	}
	now := s.data.Now()
	cst.msgs = append(cst.msgs, &message{
		id:        s.nextMsgID(),
		role:      roleUser,
		text:      displayQuestion,
		done:      true,
		createdAt: now,
	})
	firstTurn := !cst.scopeSent
	ctxPrefix := bus.FormatNow(now) + s.lockSessionLangPrefixFor(sideID) + s.chatScopePrefixFor(sideID)
	wire := ctxPrefix + wireExtraPrefix + displayQuestion
	if firstTurn {
		wire += fmt.Sprintf(
			"\n\n[side_task_scope: id=%s | parent=%s | title=%s — Readex floating follow-up card; answer concisely with clear mathematical formulas ($...$ / $$...$$) or a compact ```readex interactive block when helpful.]",
			sideID, rec.ParentID, rec.Title,
		)
		cst.scopeSent = true
	}
	cst.running = true
	s.notifyReadexCardSessionEvent(sideID)

	b := s.backendForSession(sideID)
	if b == nil {
		cst.running = false
		s.notifyReadexCardSessionEvent(sideID)
		return
	}
	// Rebind SessionFile if this card's idle runtime was previously evicted by the max-3 LRU!
	if rec.SessionFile != "" {
		boundFile, boundOK := s.sessionBackendBound(sideID)
		if sc, ok := b.(agent.SessionController); ok && sc != nil && (!boundOK || boundFile != filepath.Clean(rec.SessionFile)) {
			_, _ = sc.SwitchSession(rec.SessionFile)
			s.markSessionBackendBound(sideID, rec.SessionFile)
		}
	}
	go func() {
		if err := b.Prompt(wire); err != nil {
			s.onMainNoInv(func() {
				cst.running = false
				cst.msgs = append(cst.msgs, &message{
					id:    s.nextMsgID(),
					role:  roleNotice,
					text:  err.Error(),
					isErr: true,
					done:  true,
				})
				s.notifyReadexCardSessionEvent(sideID)
			})
		}
	}()
}

// renderReadexCardAnchor shows what a question is about: the lab values (with a
// 1-click restore), a formula or a quote.
func (s *Shell) renderReadexCardAnchor(ws readex.Workspace, tabs []readex.LabTab, card readex.FollowUpCard, sc spatialScope) {
	svc := s.ReadexService()
	accent := s.consoleAccent()
	if card.SnapshotID != "" && svc != nil {
		if snap, err := svc.GetSnapshot(card.SnapshotID); err == nil {
			ui.Row().Style(
				style.Width(style.Fill), style.Padding(6, 12), style.Gap(6), style.Align(style.Center),
				style.Background(accent.Container.Alpha(0.45)), style.NoShrink(true),
			).Children(func() {
				ui.Text("🎛 "+snap.Summary).Style(
					style.Font(mono), style.FontSize(11), style.TextColor(accent.OnContainer),
					style.Grow(1), style.MinWidth(0), style.SingleLine(true),
				).TooltipTruncated()
				s.consoleGhostBtn("rx-fc-restore-"+card.ID, s.tr("还原参数", "Restore"), func() {
					s.restoreReadexSnapshotValuesIn(ws, tabs, snap, sc)
				})
			})
		}
	} else if strings.TrimSpace(card.QuoteText) != "" {
		prefix := "❝ "
		if card.SourceKind == readex.SourceFormula {
			prefix = "∑ "
		}
		ui.Row().Style(
			style.Width(style.Fill), style.Padding(6, 12), style.Background(theme.SurfaceLow), style.NoShrink(true),
		).Children(func() {
			ui.Text(prefix+truncateRunes(strings.ReplaceAll(card.QuoteText, "\n", " "), 64, "…")).Style(
				style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true),
			).TooltipTruncated()
		})
	}
}

// renderReadexCardComposer continues one card's thread.
func (s *Shell) renderReadexCardComposer(card readex.FollowUpCard) {
	st := s.readexState()
	lk := curLook()
	draft := st.cardDrafts[card.ID]
	inKey := "rx:card:in:" + card.ID
	sendFollowUp := func() {
		txt := strings.TrimSpace(s.strSig(inKey, &draft).Peek())
		if txt == "" || card.SessionID == "" {
			return
		}
		st.cardDrafts[card.ID] = ""
		s.setStr(inKey, &draft, "")
		s.sendReadexCardTurn(card.SessionID, txt, "")
	}
	ui.Row().Style(
		style.Width(style.Fill), style.Padding(7, 14, 9, 10), style.Gap(6), style.Align(style.Center),
		style.BorderWidth(1, 0, 0, 0), style.BorderColor(lk.Divider), style.NoShrink(true),
	).Children(func() {
		s.bindInput(inKey, &draft, func(v string) { st.cardDrafts[card.ID] = v }).
			Placeholder(s.tr("在此悬浮卡内继续追问…", "Follow up in this card…")).
			OnSubmit(sendFollowUp).
			Key("rx-fc-in-"+card.ID).Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
		s.consoleQuietBtn("rx-fc-send-"+card.ID, "↑", sendFollowUp)
	})
}

func (s *Shell) ensureReadexCardHydrated(card readex.FollowUpCard) *cachedChatState {
	if s == nil || card.SessionID == "" {
		return nil
	}
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	if cst := s.sess.cache[card.SessionID]; cst != nil {
		return cst
	}
	cst := &cachedChatState{}
	s.sess.cache[card.SessionID] = cst

	rec := s.sessionByID(card.SessionID)
	if rec == nil || strings.TrimSpace(rec.SessionFile) == "" {
		return cst
	}
	sessID := card.SessionID
	sessFile := rec.SessionFile
	forkCutoffMs := rec.CreatedAt.UnixMilli() - 250

	go func() {
		b := s.backendForSession(sessID)
		sc, ok := b.(agent.SessionController)
		if !ok || sc == nil {
			return
		}
		sm, err := sc.SwitchSession(sessFile)
		if err != nil {
			return
		}
		s.markSessionBackendBound(sessID, sessFile)
		s.registerLiveReadexCardRuntime(sessID)

		// Extract only the turns belonging to this Readex follow-up card (after forkCutoffMs),
		// falling back to the final user..assistant exchange if timestamps are absent.
		startIdx := -1
		if forkCutoffMs > 0 {
			for i, item := range sm {
				if item.Role == "user" && item.Timestamp >= forkCutoffMs {
					startIdx = i
					break
				}
			}
		}
		if startIdx < 0 {
			for i := len(sm) - 1; i >= 0; i-- {
				if sm[i].Role == "user" {
					startIdx = i
					break
				}
			}
		}
		var tail []agent.SessionMessage
		if startIdx >= 0 {
			tail = sm[startIdx:]
		}
		s.onMainNoInv(func() {
			cur := s.sess.cache[sessID]
			if cur == nil || len(cur.msgs) > 0 {
				return
			}
			for _, m := range s.sessionMessagesToMsgs(tail) {
				m.id = s.nextMsgID()
				m.done = true
				cur.msgs = append(cur.msgs, m)
			}
			cur.scopeSent = len(cur.msgs) > 0
			s.notifyReadexCardSessionEvent(sessID)
		})
	}()
	return cst
}

func (s *Shell) renderReadexCardMessages(card readex.FollowUpCard) {
	cst := s.ensureReadexCardHydrated(card)
	ui.Column().Style(style.Width(style.Fill), style.Padding(10, 12), style.Gap(10)).Children(func() {
		if cst == nil || len(cst.msgs) == 0 {
			if cst != nil && cst.running {
				ui.Text(s.tr("正在准备上下文并推演回答…", "Preparing context & deriving answer…")).
					Style(style.FontSize(12), style.TextColor(theme.Ink3))
			} else {
				ui.Text(s.tr("暂无追问记录，可在下方输入框继续提问。", "No messages yet; ask a follow-up below.")).
					Style(style.FontSize(12), style.TextColor(theme.Ink3))
			}
			return
		}
		baseOpts := s.imStreamMarkdownOpts()
		agentCount := 0
		for idx, m := range cst.msgs {
			if m == nil || m.role == roleStep || (m.role == roleAgent && m.provisional && m.done) {
				continue
			}
			if m.role == roleUser {
				// Skip repeating the first user question if it matches the card header; show subsequent follow-ups cleanly.
				if idx == 0 {
					continue
				}
				ui.Row().Key(fmt.Sprintf("rxc-u-%d", m.id)).Style(
					style.Padding(6, 10), style.Radius(10), style.Background(theme.SecContainer),
				).Children(func() {
					ui.Text(m.text).Selectable().Style(style.FontSize(12), style.TextColor(theme.OnSecContainer))
				})
				continue
			}
			if m.role == roleNotice {
				fg := theme.Ink3
				if m.isErr {
					fg = theme.ErrFg
				}
				ui.Text(m.text).Style(style.FontSize(11.5), style.TextColor(fg))
				continue
			}
			agentCount++
			mOpts := s.markdownOptsForMessage(card.SessionID, m, baseOpts)
			ui.Column().Key(fmt.Sprintf("rxc-a-%d", m.id)).Style(style.Width(style.Fill)).Children(func() {
				if m.done {
					markdown.View(normalizeDigitLeadingInlineMath(m.text), mOpts)
				} else {
					sigs := streamExt(s).ensureMsgSigs(m)
					markdown.Stream(sigs.text, sigs.done, mOpts)
				}
			})
		}
		if cst.running && agentCount == 0 {
			ui.Text(s.tr("正在思考与推导…", "Deriving…")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		}
	})
}

func (s *Shell) restoreReadexSnapshotValues(ws readex.Workspace, tabs []readex.LabTab, snap readex.Snapshot) {
	s.restoreReadexSnapshotValuesIn(ws, tabs, snap, spatialScope{})
}

func (s *Shell) restoreReadexSnapshotValuesIn(ws readex.Workspace, tabs []readex.LabTab, snap readex.Snapshot, sc spatialScope) {
	vals, err := snap.Values()
	if err != nil || len(vals) == 0 {
		return
	}
	st := s.readexState()
	svc := s.ReadexService()
	targetLabID := snap.LabID
	if targetLabID == "" {
		targetLabID = ws.ActiveLabID
	}
	if targetLabID == "" && len(tabs) > 0 {
		targetLabID = tabs[0].ID
	}
	var src string
	for _, tb := range tabs {
		if tb.ID == targetLabID {
			src = tb.Source
			break
		}
	}
	inst := st.reg.Sync("readex-ws-"+ws.ID, "labtab-"+targetLabID, targetLabID, uilab.Compile(src, false))
	applyValuesMapToInstance(inst, vals)
	st.bumpLabSignal(inst.Key, false)
	if svc != nil && targetLabID != "" {
		_, _ = svc.UpdateLabValues(targetLabID, snap.ValuesJSON)
		// A torn-out question has no lab pane to switch.
		if ws.ActiveLabID != targetLabID && !sc.alone {
			s.setReadexActiveLab(sc, ws, targetLabID)
		}
	}
	s.consoleToast(s.tr("已还原当时实验参数：", "Restored parameter snapshot: ") + snap.Summary)
}

func (s *Shell) renderReadexModals(ws readex.Workspace, sc spatialScope) {
	st := s.readexState()
	svc := s.ReadexService()
	if svc == nil {
		return
	}

	if st.newWsOpen {
		closeNewWs := func() {
			st.newWsOpen = false
			st.bumpWorkspaceRev()
		}
		s.consoleModalDialog("rx-new-ws-modal", s.tr("新建 Intelligent UI 精读空间", "New Intelligent UI Workspace"),
			s.tr("粘贴论文章节、公式推导或技术笔记 Markdown，进入双栏仿真与悬浮追问。", "Paste a Markdown chapter, mathematical proof, or technical note for split-pane simulation & floating follow-ups."),
			540, closeNewWs, func() {
				modalFieldLabel(s.tr("精读主题", "Title"))
				s.bindInput("rx:newws:title", &st.newWsTitle, nil).
					Placeholder(s.tr("例如：拉格朗日力学与双摆流形推导", "e.g., Lagrangian Mechanics & Torus Manifold")).
					Key("rx-newws-title").Style(style.Width(style.Fill), s.consoleInputStyle())
				modalFieldLabel(s.tr("精读正文（支持 $...$ 与 $$...$$ 数学公式）", "Markdown Content (supports $...$ and $$...$$ TeX formulas)"))
				s.bindArea("rx:newws:doc", &st.newWsDoc, nil).Lines(5, 10).
					Placeholder(s.tr("# 第一节 ...\n\n输入或粘贴要精读的文稿内容…", "# Section 1 ...\n\nPaste Markdown content to study...")).
					Key("rx-newws-doc").Style(modalAreaStyle())
				modalFooter(func() {
					s.consoleQuietBtn("rx-newws-cancel", s.tr("取消", "Cancel"), closeNewWs)
					s.consolePrimaryBtn("rx-newws-create", s.tr("创建并打开", "Create & Open"), func() {
						ti := strings.TrimSpace(s.strSig("rx:newws:title", &st.newWsTitle).Peek())
						doc := strings.TrimSpace(s.strSig("rx:newws:doc", &st.newWsDoc).Peek())
						if ti == "" {
							ti = s.tr("未命名精读笔记", "Untitled Readex Note")
						}
						if doc == "" {
							doc = "# " + ti + "\n\n" + s.tr("划选任意句子、点击数学公式，或在左侧添加 `<Lab>` 参数仿真实验台即可开始交互精读。", "Select text, click formulas, or add an interactive <Lab> on the left.")
						}
						created, err := svc.CreateWorkspace(readex.Workspace{
							Title:         ti,
							DocTitle:      ti,
							DocMarkdown:   doc,
							BaseSessionID: s.activeSessID(),
							LayoutMode:    readex.LayoutSplit,
						})
						if err != nil {
							s.consoleToast(err.Error())
							return
						}
						s.setStr("rx:newws:title", &st.newWsTitle, "")
						s.setStr("rx:newws:doc", &st.newWsDoc, "")
						st.newWsOpen = false
						s.openReadexWorkspace(sc, created.ID, false)
					})
				})
			})
	}

	if st.addLabOpen {
		closeAddLab := func() {
			st.addLabOpen = false
			st.bumpWorkspaceRev()
		}
		s.consoleModalDialog("rx-add-lab-modal", s.tr("添加交互参数实验台", "Add Interactive Lab Tab"),
			s.tr("输入 <Lab> 标签描述（支持 <Slider>、<Preset>、<Plot>、<Diagram>、<Scene3D>）。", "Enter <Lab> markup (<Slider>, <Preset>, <Plot>, <Diagram>, <Scene3D>)."),
			560, closeAddLab, func() {
				modalFieldLabel(s.tr("实验台标题", "Lab Title"))
				s.bindInput("rx:newlab:title", &st.newLabTitle, nil).
					Placeholder(s.tr("例如：阻尼谐振子相空间", "e.g., Damped Harmonic Oscillator")).
					Key("rx-newlab-title").Style(style.Width(style.Fill), s.consoleInputStyle())
				modalFieldLabel(s.tr("<Lab> 源码", "<Lab> Markup"))
				s.bindArea("rx:newlab:src", &st.newLabSource, nil).Lines(6, 12).
					Placeholder(`<Lab title="阻尼谐振子">
  <Slider name="g" label="阻尼系数 γ" min="0" max="1.5" step="0.05" value="0.25" />
  <Slider name="w" label="角频率 ω" min="1" max="10" step="0.2" value="4.0" />
  <Plot title="位移响应 x(t)" x="t" from="0" to="10">
    <Curve y="exp(-g*t)*cos(w*t)" label="x(t)" />
    <Curve y="exp(-g*t)" label="包络线" dashed tone="muted" />
  </Plot>
</Lab>`).
					Key("rx-newlab-src").Style(modalAreaStyle())
				modalFooter(func() {
					s.consoleQuietBtn("rx-newlab-cancel", s.tr("取消", "Cancel"), closeAddLab)
					s.consolePrimaryBtn("rx-newlab-save", s.tr("添加实验标签", "Add Lab Tab"), func() {
						ti := strings.TrimSpace(s.strSig("rx:newlab:title", &st.newLabTitle).Peek())
						src := strings.TrimSpace(s.strSig("rx:newlab:src", &st.newLabSource).Peek())
						if src == "" {
							src = defaultOscillatorLabSource
						}
						if ti == "" {
							if c := uilab.Compile(src, false); c != nil && c.Title != "" {
								ti = c.Title
							} else {
								ti = s.tr("新实验台", "New Lab")
							}
						}
						tab, err := svc.UpsertLabTab(readex.LabTab{
							WorkspaceID: ws.ID,
							Title:       ti,
							Source:      src,
						})
						if err != nil {
							s.consoleToast(err.Error())
							return
						}
						s.setReadexActiveLab(sc, ws, tab.ID)
						s.setStr("rx:newlab:title", &st.newLabTitle, "")
						s.setStr("rx:newlab:src", &st.newLabSource, "")
						st.addLabOpen = false
						st.bumpWorkspaceRev()
					})
				})
			})
	}

	s.renderReadexCollabModal(ws)
}
