package shell

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/loop"
	"agentlite/internal/memory"
	"agentlite/internal/modules"
	"agentlite/internal/theme"
)

// loopsNav abstracts navigation state so torn-out floating cards (sc.f != nil)
// maintain an isolated drill-down stack without hijacking the main Board window.
type loopsNav struct {
	s         *Shell
	st        *loopsShellState
	sc        spatialScope
	inProject bool
}

func (s *Shell) newLoopsNav(sc spatialScope, inProject bool) loopsNav {
	return loopsNav{s: s, st: s.loopsState(), sc: sc, inProject: inProject}
}

func (n loopsNav) surfaceKey() string {
	if n.sc.f != nil {
		return "card:" + n.sc.f.id
	}
	return "board"
}

func (n loopsNav) activeIDs() (loopID, insightID string) {
	bLoop, bIns := n.st.getActiveIDs()
	if n.sc.f != nil {
		return n.sc.get("loops.loop", bLoop), n.sc.get("loops.insight", bIns)
	}
	return bLoop, bIns
}

func (n loopsNav) navigate(loopID, insightID string) {
	if n.sc.f != nil {
		n.sc.set("loops.loop", loopID)
		n.sc.set("loops.insight", insightID)
		return
	}
	n.st.setActiveIDs(loopID, insightID)
	n.st.deleteLoopArmedID = ""
	if insightID != "" {
		n.st.insightSubTab = "solutions"
	}
	if n.inProject {
		n.s.openModuleBoardPage(loopsModuleID, loopsPageID)
	}
	n.s.touchLoopsUI()
}

// loopsPrimaryBtn renders a unified Teal primary button across all Loops surfaces
// so primary actions never mix Teal and Indigo on the same screen.
func (s *Shell) loopsPrimaryBtn(key, label string, onClick func()) {
	accent := theme.Seed(theme.SeedTeal)
	ui.Row().Key(key).Role(ui.RoleButton).Label(label).Style(
		style.Height(30), style.Padding(0, 13), style.Radius(999), style.Gap(5),
		style.Align(style.Center), style.Justify(style.Center),
		style.Background(accent.Primary), style.NoShrink(true),
		style.Cursor(style.CursorPointer),
	).Children(func() {
		ui.Text(label).Style(
			style.FontSize(12.5), style.FontWeight(600), style.TextColor(accent.OnPrimary),
			style.SingleLine(true),
		)
	}).OnClick(onClick)
}

// renderLoopsBoardPage renders the full responsive Loops module workspace:
//   - Desktop (>= 768px): Stitch-Loop-style main canvas + collapsible right-hand Co-Pilot drawer
//   - Compact (< 768px, e.g. 400x640 torn-out card): Single-column mobile drill-down decision inbox
func (s *Shell) renderLoopsBoardPage() {
	st := s.loopsState()
	sc := s.captureSpatialScope()

	s.consoleModalRoot("loops-root", ui.Column().Key("loops-root").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.Grow(1), style.MinHeight(0),
		style.Background(theme.SurfaceLowest), style.Position(style.Relative), modalHostStyle(),
	), func() {
		ui.Dynamic(func() {
			_ = st.revSig.Get()
			_ = s.themeSig().Get()
			lk := curLook() // Evaluated inside Dynamic so live dark/light switches update immediately!
			scNow := sc
			if scNow.f != nil {
				if w := s.trackSurfaceCardResize(scNow.f); w > 0 {
					scNow.compact = w < spatialCompactMaxW
				}
			}
			scNow.run(func() { s.renderLoopsPageBody(scNow, lk) })
		})
	})
}

func (s *Shell) renderLoopsPageBody(sc spatialScope, lk theme.Look) {
	svc := s.LoopsService()
	if svc == nil {
		fine(s.tr("Loops 存储初始化失败。", "Failed to initialize Loops store."))
		return
	}
	st := s.loopsState()
	snap := s.getLoopsSnapshot()
	nav := s.newLoopsNav(sc, false)

	if sc.compact {
		s.renderLoopsCompactShell(svc, st, snap, nav, lk)
	} else {
		winW := s.currentSurfaceWidth()
		stageNarrow := st.copilotOpen && winW > 0 && (winW-321) < 820

		ui.Column().Key("loops-desk").Style(
			style.Width(style.Fill), style.Height(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			s.renderLoopsDesktopTopBar(svc, st, snap, nav)
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

			ui.Row().Key("loops-desk-split").Style(
				style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
			).Children(func() {
				ui.Column().Key("loops-main-stage").Style(
					style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.MinHeight(0),
					style.Background(theme.Surface),
				).Children(func() {
					s.renderLoopsMainStage(svc, st, snap, nav, lk, false, stageNarrow)
				})

				if st.copilotOpen {
					ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(theme.Line), style.NoShrink(true))
					s.renderLoopsCopilotDrawer(svc, st, snap, nav)
				}
			})
		})
	}

	activeLoopID, _ := nav.activeIDs()
	surfKey := nav.surfaceKey()
	if st.addModalOpen && (st.addModalSurface == "" || st.addModalSurface == surfKey) {
		s.renderAddLoopModal(svc, st, snap, nav)
	}
	if st.editingSolID != "" && (st.editingSolSurface == "" || st.editingSolSurface == surfKey) {
		s.renderEditSolutionModal(svc, st)
	}
	if st.metricModal && activeLoopID != "" && (st.metricModalSurface == "" || st.metricModalSurface == surfKey) {
		s.renderAddMetricModal(svc, st, activeLoopID)
	}
}

func (s *Shell) renderLoopsDesktopTopBar(svc *loop.Service, st *loopsShellState, snap *loopsViewSnapshot, nav loopsNav) {
	accent := theme.Seed(theme.SeedTeal)
	activeLoopID, activeInsightID := nav.activeIDs()
	projects := snap.nonVaultProjects

	ui.Row().Key("loops-topbar").Style(
		style.Height(50), style.Width(style.Fill), style.Padding(0, 18),
		style.Align(style.Center), style.Gap(8), style.NoShrink(true),
		style.Background(theme.Surface),
	).Children(func() {
		if activeLoopID == "" && activeInsightID == "" {
			ui.Text("Loops").Style(style.FontSize(16), style.FontWeight(700), style.TextColor(theme.Ink), style.NoShrink(true), style.SingleLine(true))
			ui.Text(s.tr("本机跨项目业务巡检", "Cross-Project Governance")).Style(
				style.FontSize(12), style.TextColor(theme.Ink3), style.SingleLine(true),
			)
		} else {
			ui.Row().Key("loops-bc-home").Role(ui.RoleButton).Label("← Loops").Style(
				style.Height(28), style.Padding(0, 10), style.Radius(8), style.Align(style.Center),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Children(func() {
				ui.Text("← Loops").Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true))
			}).OnClick(func() {
				nav.navigate("", "")
			})
			if activeLoopID != "" {
				if l, ok := snap.loopsByID[activeLoopID]; ok {
					ui.Text("/").Style(style.FontSize(12), style.TextColor(theme.Ink3), style.NoShrink(true))
					if activeInsightID == "" {
						ui.Text(l.Icon + " " + l.Title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					} else {
						ui.Row().Key("loops-bc-loop").Role(ui.RoleButton).Label(l.Title).Style(
							style.Height(28), style.Padding(0, 8), style.Radius(8), style.Align(style.Center),
							style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
						).Children(func() {
							ui.Text(l.Icon + " " + l.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true), style.MaxWidth(210))
						}).OnClick(func() {
							nav.navigate(activeLoopID, "")
						})
					}
				}
			}
			if activeInsightID != "" {
				if ins, ok := snap.insightsByID[activeInsightID]; ok {
					ui.Text("/").Style(style.FontSize(12), style.TextColor(theme.Ink3), style.NoShrink(true))
					ui.Text(ins.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true), style.MaxWidth(260))
				}
			}
		}

		ui.Box().Style(style.Grow(1))

		// Project scope quick filter & Run button shown only when Loops exist (keeps zero-state clean!)
		if len(snap.overviews) > 0 {
			if activeLoopID == "" && activeInsightID == "" && len(projects) > 0 {
				s.renderLoopsProjectFilterStrip(st, projects, accent)
			}

			running := st.isLoopRunning(activeLoopID)
			runLbl := s.tr("立即巡检", "Run Now")
			if running {
				runLbl = s.tr("巡检中…", "Running…")
			}
			ui.Row().Key("loops-run-btn").Role(ui.RoleButton).Label(runLbl).Style(
				style.Height(30), style.Padding(0, 11), style.Radius(999), style.Align(style.Center),
				style.Background(theme.SurfaceContainer), style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Children(func() {
				ui.Text(runLbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true))
			}).OnClick(func() {
				if running {
					return
				}
				if activeLoopID != "" {
					s.runLoopFromUI(svc, activeLoopID, func(rec loop.RunRecord, err error) {
						if err != nil {
							s.loopsToast(err.Error())
						} else {
							s.loopsToast(rec.Summary)
						}
					})
				} else {
					for _, ov := range snap.overviews {
						if ov.Loop.Status == loop.StatusActive {
							s.runLoopFromUI(svc, ov.Loop.ID, nil)
						}
					}
					s.loopsToast(fmt.Sprintf("已完成 %d 个 Loop 巡检", len(snap.overviews)))
				}
			})
		}

		// + Create Loop (NoShrink + SingleLine guarantees zero vertical character wrapping at 1024px!)
		ui.Row().Key("loops-create-btn").Role(ui.RoleButton).Label(s.tr("新建 Loop", "Create Loop")).Style(
			style.Height(30), style.Padding(0, 12), style.Radius(999), style.Gap(5),
			style.Align(style.Center), style.Background(accent.Primary),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Children(func() {
			ui.Icon(lucide.Plus()).Style(style.FontSize(13), style.TextColor(accent.OnPrimary), style.NoShrink(true))
			ui.Text(s.tr("新建 Loop", "Create Loop")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(accent.OnPrimary), style.SingleLine(true))
		}).OnClick(func() {
			s.openAddLoopModalForSurface("", nav.surfaceKey())
		})

		// Co-Pilot drawer toggle with crisp active highlight in both dark & light themes
		cpBg, cpFg := theme.SurfaceContainer, theme.Ink2
		if st.copilotOpen {
			cpBg, cpFg = accent.Container, accent.OnContainer
		}
		ui.Row().Key("loops-cp-toggle").Role(ui.RoleButton).Label(s.tr("副驾", "Co-Pilot")).Style(
			style.Height(30), style.Padding(0, 11), style.Radius(999), style.Gap(5),
			style.Align(style.Center), style.Background(cpBg),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Children(func() {
			ui.Icon(lucide.Sparkles()).Style(style.FontSize(13), style.TextColor(cpFg), style.NoShrink(true))
			ui.Text(s.tr("副驾", "Co-Pilot")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(cpFg), style.SingleLine(true))
		}).OnClick(func() {
			st.copilotOpen = !st.copilotOpen
			s.touchLoopsUI()
		})

		s.renderTearOutBtn("module:"+loopsModuleID+"/"+loopsPageID, "loops-tear-out")
	})
}

func (s *Shell) renderLoopsProjectFilterStrip(st *loopsShellState, projects []loop.ProjectRef, accent theme.SeedPalette) {
	pill := func(id, label string, maxW float32) {
		on := st.filterProjectID == id
		bg, fg := theme.SurfaceContainer, theme.Ink2
		if on {
			bg, fg = accent.Container, accent.OnContainer
		}
		stAttrs := style.Of(
			style.Height(26), style.Padding(0, 10), style.Radius(999),
			style.Align(style.Center), style.Background(bg), style.Cursor(style.CursorPointer),
		)
		if maxW > 0 {
			stAttrs = style.Of(stAttrs, style.MaxWidth(maxW))
		}
		ui.Row().Key("lpf-"+id).Role(ui.RoleButton).Label(label).Style(stAttrs).Children(func() {
			ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
		}).OnClick(func() {
			st.filterProjectID = id
			s.touchLoopsUI()
		})
	}
	ui.Row().Style(style.Gap(4), style.Align(style.Center), style.MinWidth(0)).Children(func() {
		pill("", fmt.Sprintf("全部项目 (%d)", len(projects)), 110)
		limit := len(projects)
		if !st.showAllFilterProjs && limit > 2 {
			limit = 2
		}
		for i := 0; i < limit; i++ {
			pill(projects[i].ID, projects[i].Title, 128)
		}
		if len(projects) > 2 {
			moreLbl := fmt.Sprintf("+%d", len(projects)-2)
			if st.showAllFilterProjs {
				moreLbl = "收起"
			}
			ui.Row().Key("lpf-more").Role(ui.RoleButton).Label(moreLbl).Style(
				style.Height(26), style.Padding(0, 8), style.Radius(999), style.NoShrink(true),
				style.Align(style.Center), style.Background(theme.SurfaceContainer), style.Cursor(style.CursorPointer),
			).Children(func() {
				ui.Text(moreLbl).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.SingleLine(true))
			}).OnClick(func() {
				st.showAllFilterProjs = !st.showAllFilterProjs
				s.touchLoopsUI()
			})
		}
	})
}

func (s *Shell) renderLoopsMainStage(
	svc *loop.Service,
	st *loopsShellState,
	snap *loopsViewSnapshot,
	nav loopsNav,
	lk theme.Look,
	compact bool,
	stackOptions bool,
) {
	activeLoopID, activeInsightID := nav.activeIDs()
	if activeInsightID != "" {
		if ins, ok := snap.insightsByID[activeInsightID]; ok {
			s.renderLoopInsightDetailView(svc, st, snap, nav, ins, compact, stackOptions || compact)
			return
		}
	}
	if activeLoopID != "" {
		if ov, ok := snap.overviewsByLoop[activeLoopID]; ok {
			s.renderSingleLoopDetailView(svc, st, snap, nav, ov, compact)
			return
		}
	}

	var filtered []loop.LoopOverview
	for _, ov := range snap.overviews {
		if st.filterProjectID == "" {
			filtered = append(filtered, ov)
			continue
		}
		if p, ok := snap.projByID[st.filterProjectID]; ok {
			if ov.Loop.CoversProjectRef(p) {
				filtered = append(filtered, ov)
			}
		} else if ov.Loop.CoversProject(st.filterProjectID) {
			filtered = append(filtered, ov)
		}
	}
	s.renderLoopsOverviewList(svc, st, snap, nav, filtered, lk, compact)
}

func (s *Shell) renderLoopsOverviewList(
	svc *loop.Service,
	st *loopsShellState,
	snap *loopsViewSnapshot,
	nav loopsNav,
	overviews []loop.LoopOverview,
	_ theme.Look,
	compact bool,
) {
	accent := theme.Seed(theme.SeedTeal)
	projNames := map[string]string{}
	for _, p := range snap.projects {
		projNames[p.ID] = p.Title
	}

	pad := float32(22)
	if compact {
		pad = 12
	}

	sv := ui.ScrollView().Key("loops-ov-sv").TrackScroll(s.consoleScrollState("loops:ov")).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	)
	sv.Children(func() {
		ui.Column().Style(
			style.Width(style.Fill), style.MaxWidth(960), style.Margin(0, style.AutoMargin),
			style.Padding(pad, pad, 36, pad), style.Gap(14),
		).Children(func() {
			if len(overviews) == 0 {
				s.renderLoopsZeroStateCatalog(svc, st, nav, snap.nonVaultProjects, accent, compact)
				return
			}
			for _, ov := range overviews {
				ov := ov
				s.renderLoopOverviewCard(svc, st, nav, ov, projNames, len(snap.nonVaultProjects), compact)
			}
		})
	})
}

func (s *Shell) renderLoopsZeroStateCatalog(svc *loop.Service, st *loopsShellState, nav loopsNav, projects []loop.ProjectRef, accent theme.SeedPalette, compact bool) {
	ui.Column().Key("loops-zero").Style(
		style.Width(style.Fill), style.Padding(18), style.Gap(14), style.Radius(16),
		style.Background(theme.SurfaceContainer), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
			ui.Text("🔄").Style(style.FontSize(22), style.NoShrink(true))
			ui.Column().Style(style.Gap(3), style.Grow(1), style.MinWidth(0)).Children(func() {
				ui.Text(s.tr("开启跨项目业务持续巡检（Loops）", "Start Cross-Project Business Loops")).Style(
					style.FontSize(15.5), style.FontWeight(700), style.TextColor(theme.Ink),
				)
				ui.Text(fmt.Sprintf("在本机自动巡检你可访问的 %d 个项目：先测确定性业务指标、带原文证据报风险，再给 A/B 两套方案供你拍板。", len(projects))).Style(
					style.FontSize(12.5), style.TextColor(theme.Ink2),
				)
			})
		})

		packs := s.AvailableLoopPacks()
		for _, pk := range packs {
			pk := pk
			if len(pk.Spec.Templates) == 0 {
				continue
			}
			tpl := pk.Spec.Templates[0]
			ui.Row().Key("lp-zero-pk-"+pk.ID).Style(
				style.Width(style.Fill), style.Padding(12, 14), style.Radius(12), style.Gap(12),
				style.Align(style.Center), style.Background(theme.Surface),
				style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Text(firstNonEmptyLoopStr(tpl.Icon, "🔄")).Style(style.FontSize(18), style.NoShrink(true))
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Text(tpl.Title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					if !compact {
						ui.Text(pk.Description).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.MaxLines(2))
					}
				})
				ui.Row().Key("lp-zero-add-"+pk.ID).Role(ui.RoleButton).Label("启用 "+tpl.Title).Style(
					style.Height(28), style.Padding(0, 12), style.Radius(999), style.Align(style.Center),
					style.Background(accent.Container), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(s.tr("启用并体检", "Enable")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(accent.OnContainer), style.SingleLine(true))
				}).OnClick(func() {
					var pids []string
					if st.filterProjectID != "" {
						pids = []string{st.filterProjectID}
					}
					s.instantiatePackTemplate(svc, pk, tpl, pids)
				})
			})
		}

		ui.Row().Style(style.Justify(style.End)).Children(func() {
			s.consoleQuietBtn("lp-zero-custom", s.tr("+ 自定义巡检目标…", "+ Custom Loop…"), func() {
				s.openAddLoopModalForSurface("", nav.surfaceKey())
			})
		})
	})
}

func (s *Shell) instantiatePackTemplate(svc *loop.Service, pk loop.PackCatalogEntry, tpl modules.LoopTemplateSpec, projectIDs []string) {
	var specs []loop.MetricSpec
	for _, m := range pk.Spec.Metrics {
		if len(tpl.Metrics) == 0 || slices.Contains(tpl.Metrics, m.ID) {
			specs = append(specs, loop.MetricSpec{Def: m})
		}
	}
	created, err := svc.Store().CreateLoop(loop.Loop{
		PackID:         pk.ID,
		TemplateID:     tpl.ID,
		PackVersion:    pk.Version,
		Title:          tpl.Title,
		Icon:           tpl.Icon,
		Domain:         pk.Spec.Domain,
		Objective:      tpl.Objective,
		ProjectIDs:     projectIDs,
		SchedulePreset: firstNonEmptyLoopStr(tpl.DefaultSchedule, "workday_morning"),
		RubricMD:       tpl.RubricMarkdown,
		MustReport:     pk.Spec.MustReport,
		SemanticMode:   loop.SemanticModeOff,
		Status:         loop.StatusActive,
	}, specs)
	if err != nil {
		s.loopsToast(err.Error())
		return
	}
	s.runLoopFromUI(svc, created.ID, func(rec loop.RunRecord, rerr error) {
		if rerr != nil {
			s.loopsToast(rerr.Error())
		} else {
			s.loopsToast(fmt.Sprintf("已启用「%s」：%s", created.Title, rec.Summary))
		}
	})
}

func (s *Shell) renderLoopOverviewCard(
	svc *loop.Service,
	st *loopsShellState,
	nav loopsNav,
	ov loop.LoopOverview,
	projNames map[string]string,
	totalNonVault int,
	compact bool,
) {
	l := ov.Loop
	hLabel, hBg, hFg := loopHealthStyle(l.Health)
	narrowRow := compact && s.currentSurfaceWidth() > 0 && s.currentSurfaceWidth() < 370

	ui.Column().Key("loop-card-"+l.ID).Style(
		style.Width(style.Fill), style.Padding(16, 18), style.Gap(12), style.Radius(16),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(firstNonEmptyLoopStr(l.Icon, "🔄")).Style(style.FontSize(17), style.NoShrink(true))
			ui.Row().Key("loop-open-"+l.ID).Role(ui.RoleButton).Label(l.Title).Style(
				style.Align(style.Center), style.Gap(6), style.Grow(1), style.MinWidth(0), style.Cursor(style.CursorPointer),
			).Children(func() {
				ui.Text(l.Title).Style(style.FontSize(15), style.FontWeight(700), style.TextColor(theme.Ink), style.SingleLine(true))
			}).OnClick(func() {
				nav.navigate(l.ID, "")
			})

			ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(hBg), style.NoShrink(true)).Children(func() {
				ui.Text(hLabel).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(hFg), style.SingleLine(true))
			})

			scopeLabel := fmt.Sprintf("全部项目 (%d)", totalNonVault)
			if len(l.ProjectIDs) > 0 {
				if len(l.ProjectIDs) == 1 && projNames[l.ProjectIDs[0]] != "" {
					scopeLabel = projNames[l.ProjectIDs[0]]
				} else {
					scopeLabel = fmt.Sprintf("%d 个项目", len(l.ProjectIDs))
				}
			}
			if !compact {
				ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(theme.SurfaceContainer), style.MaxWidth(150), style.NoShrink(true)).Children(func() {
					ui.Text(scopeLabel).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.SingleLine(true))
				})
				ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(theme.SurfaceContainer), style.NoShrink(true)).Children(func() {
					ui.Text(formatSchedulePresetLabel(l.SchedulePreset)).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
			}

			runBtnLbl := s.tr("巡检", "Run")
			if st.isLoopRunning(l.ID) {
				runBtnLbl = s.tr("巡检中…", "Running…")
			}
			s.consoleQuietBtn("loop-card-run-"+l.ID, runBtnLbl, func() {
				s.runLoopFromUI(svc, l.ID, func(rec loop.RunRecord, rerr error) {
					if rerr != nil {
						s.loopsToast(rerr.Error())
					} else {
						s.loopsToast(rec.Summary)
					}
				})
			})
		})

		if l.HealthReason != "" {
			ui.Text(l.HealthReason).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
		}

		if ov.PendingRubricCard != nil {
			s.renderRubricDistillBubble(svc, st, *ov.PendingRubricCard)
		}

		if len(ov.Metrics) > 0 {
			if compact {
				// Full-width single-column metric pills in 340..420px cards so provenance text never clips!
				ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					for _, m := range ov.Metrics {
						s.renderLoopMetricPill(m, l.RunCount, true)
					}
				})
			} else {
				ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Wrap(true)).Children(func() {
					for _, m := range ov.Metrics {
						s.renderLoopMetricPill(m, l.RunCount, false)
					}
				})
			}
		}

		ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
			ui.Text(fmt.Sprintf("%d 项待决建议", ov.SuggestionsCount)).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(fmt.Sprintf("· %d 项待审变更", ov.InReviewCount)).Style(style.FontSize(12), style.TextColor(theme.Ink2))
			ui.Text(fmt.Sprintf("· %d 项已解决", ov.ResolvedCount)).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			if ov.QueuedCount > 0 {
				ui.Text(fmt.Sprintf("· %d 项排队待展示", ov.QueuedCount)).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			}
			if l.FilteredCount > 0 {
				ui.Text(fmt.Sprintf("· %d 项按规则静默过滤", l.FilteredCount)).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			}
		})

		if len(ov.TopInsights) > 0 {
			ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
				for _, ins := range ov.TopInsights {
					ins := ins
					pBg, pFg := priorityBadgeColors(ins.Priority)
					ui.Row().Key("ov-ins-"+ins.ID).Role(ui.RoleButton).Label(ins.Title).Style(
						style.Width(style.Fill), style.Padding(8, 10), style.Radius(10), style.Gap(8),
						style.Align(style.Center), style.Background(theme.Surface),
						style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Children(func() {
						ui.Box().Style(style.Padding(1, 6), style.Radius(6), style.Background(pBg), style.NoShrink(true)).Children(func() {
							ui.Text(strings.ToUpper(ins.Priority)).Style(style.Font(mono), style.FontSize(10), style.FontWeight(700), style.TextColor(pFg))
						})
						ui.Text(ins.Title).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
						ctaLbl := s.tr("查看方案 →", "Options →")
						if narrowRow {
							ctaLbl = "›"
						}
						ui.Text(ctaLbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.NoShrink(true), style.SingleLine(true))
					}).OnClick(func() {
						nav.navigate(l.ID, ins.ID)
					})
				}
			})
		}
	})
}

func (s *Shell) renderLoopMetricPill(m loop.MetricSpec, runCount int, compact bool) {
	valText := "待首轮测算"
	deltaText := ""
	provText := ""
	if m.LatestRes != nil {
		valText = m.LatestRes.FormattedValue
		deltaText = m.LatestRes.FormattedDelta
		provText = m.LatestRes.ProvenanceLabel()
	}
	if compact {
		ui.Column().Key("lm-pill-"+m.ID).Style(
			style.Width(style.Fill), style.Padding(7, 10), style.Radius(10), style.Gap(2),
			style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Text(m.Def.Name).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.Grow(1), style.SingleLine(true))
				ui.Text(valText).Style(style.Font(mono), style.FontSize(14), style.FontWeight(700), style.TextColor(theme.Ink), style.NoShrink(true))
				if deltaText != "" {
					good := (m.Def.Direction == "down" && strings.HasPrefix(deltaText, "-")) ||
						(m.Def.Direction == "up" && strings.HasPrefix(deltaText, "+"))
					dFg := theme.WaitFg
					if good {
						dFg = theme.Seed(theme.SeedMoss).Primary
					}
					ui.Text(deltaText).Style(style.Font(mono), style.FontSize(11), style.FontWeight(600), style.TextColor(dFg), style.NoShrink(true))
				} else if m.LatestRes != nil {
					baseLbl := "基线"
					if runCount > 1 {
						baseLbl = "持平"
					}
					ui.Text(baseLbl).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.NoShrink(true))
				}
			})
			if provText != "" {
				ui.Text(provText).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.SingleLine(true))
			}
		})
		return
	}

	ui.Column().Key("lm-pill-"+m.ID).Style(
		style.Grow(1), style.MinWidth(210), style.Padding(10, 12), style.Radius(12), style.Gap(4),
		style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Text(m.Def.Name).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.SingleLine(true))
		ui.Row().Style(style.Align(style.Baseline), style.Gap(8)).Children(func() {
			ui.Text(valText).Style(style.Font(mono), style.FontSize(17), style.FontWeight(700), style.TextColor(theme.Ink))
			if deltaText != "" {
				good := (m.Def.Direction == "down" && strings.HasPrefix(deltaText, "-")) ||
					(m.Def.Direction == "up" && strings.HasPrefix(deltaText, "+"))
				dFg := theme.WaitFg
				if good {
					dFg = theme.Seed(theme.SeedMoss).Primary
				}
				ui.Text(deltaText).Style(style.Font(mono), style.FontSize(11.5), style.FontWeight(600), style.TextColor(dFg))
			} else if m.LatestRes != nil {
				baseLbl := "基线"
				if runCount > 1 {
					baseLbl = "持平"
				}
				ui.Text(baseLbl).Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
			}
		})
		if provText != "" {
			ui.Text(provText).Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
		}
	})
}

func (s *Shell) renderRubricDistillBubble(svc *loop.Service, st *loopsShellState, card loop.RubricSuggestion) {
	accent := theme.Seed(theme.SeedIris)
	ui.Row().Key("rub-sug-"+card.ID).Style(
		style.Width(style.Fill), style.Padding(10, 12), style.Radius(12), style.Gap(10),
		style.Align(style.Center), style.Background(accent.Container),
	).Children(func() {
		ui.Icon(lucide.Sparkles()).Style(style.FontSize(15), style.TextColor(accent.OnContainer), style.NoShrink(true))
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text("建议提炼为本 Loop 评审规则（RUBRIC.md）").Style(style.FontSize(12), style.FontWeight(700), style.TextColor(accent.OnContainer))
			ui.Text(card.ProposedRule).Style(style.FontSize(11.5), style.TextColor(accent.OnContainer), style.MaxLines(2))
		})
		s.loopsPrimaryBtn("rub-acc-"+card.ID, "写入规则", func() {
			updated, err := svc.Store().DecideRubricSuggestion(card.ID, true)
			if err == nil {
				// Invalidate cached editor draft so RUBRIC.md editor shows the newly accepted rule (L-25)!
				delete(st.rubricDrafts, updated.ID)
			}
			s.bumpLoopsRevOnUI()
			s.loopsToast("已写入 RUBRIC.md 巡检规则")
		})
		s.consoleQuietBtn("rub-dis-"+card.ID, "忽略", func() {
			_, _ = svc.Store().DecideRubricSuggestion(card.ID, false)
			s.bumpLoopsRevOnUI()
		})
	})
}

// ==================== SINGLE LOOP DETAIL VIEW (Tasks | Facts | Rubric | Activity) ====================

func (s *Shell) renderSingleLoopDetailView(
	svc *loop.Service,
	st *loopsShellState,
	snap *loopsViewSnapshot,
	nav loopsNav,
	ov loop.LoopOverview,
	compact bool,
) {
	l := ov.Loop
	pad := float32(22)
	if compact {
		pad = 12
	}
	facts := snap.factsByLoop[l.ID]

	sv := ui.ScrollView().Key("loop-det-sv-"+l.ID).TrackScroll(s.consoleScrollState("loops:det:"+l.ID)).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	)
	sv.Children(func() {
		ui.Column().Style(
			style.Width(style.Fill), style.MaxWidth(940), style.Margin(0, style.AutoMargin),
			style.Padding(pad, pad, 36, pad), style.Gap(14),
		).Children(func() {
			ui.Text(l.Icon + " " + l.Title).Style(style.FontSize(17.5), style.FontWeight(700), style.TextColor(theme.Ink), style.Width(style.Fill))
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				// Interactive schedule preset cycler
				s.consoleQuietBtn("ld-sched-"+l.ID, "频率："+formatSchedulePresetLabel(l.SchedulePreset), func() {
					nextPreset := nextSchedulePreset(l.SchedulePreset)
					_, _ = svc.Store().UpdateLoopMeta(l.ID, func(cur *loop.Loop) error {
						cur.SchedulePreset = nextPreset
						return nil
					})
					s.bumpLoopsRevOnUI()
					s.loopsToast("已切换巡检频率为：" + formatSchedulePresetLabel(nextPreset))
				})

				s.consoleQuietBtn("ld-add-metric", s.tr("+ 添加指标", "+ Add Metric"), func() {
					st.metricModal = true
					st.metricModalSurface = nav.surfaceKey()
					s.touchLoopsUI()
				})

				pauseLbl := s.tr("暂停", "Pause")
				if l.Status == loop.StatusPaused {
					pauseLbl = s.tr("恢复", "Resume")
				}
				s.consoleQuietBtn("ld-pause", pauseLbl, func() {
					_, _ = svc.Store().UpdateLoopMeta(l.ID, func(cur *loop.Loop) error {
						if cur.Status == loop.StatusPaused {
							cur.Status = loop.StatusActive
						} else {
							cur.Status = loop.StatusPaused
						}
						return nil
					})
					s.bumpLoopsRevOnUI()
				})

				// Two-step inline delete confirmation (L-33)
				if st.deleteLoopArmedID == l.ID {
					s.consoleQuietBtn("ld-del-confirm-"+l.ID, "确认删除", func() {
						if err := svc.Store().DeleteLoop(l.ID); err != nil {
							s.loopsToast(err.Error())
							return
						}
						st.deleteLoopArmedID = ""
						delete(st.rubricDrafts, l.ID)
						nav.navigate("", "")
						s.bumpLoopsRevOnUI()
						s.loopsToast("已删除巡检 Loop")
					})
					s.consoleQuietBtn("ld-del-cancel-"+l.ID, "取消", func() {
						st.deleteLoopArmedID = ""
						s.touchLoopsUI()
					})
				} else {
					s.consoleQuietBtn("ld-del-"+l.ID, "删除", func() {
						st.deleteLoopArmedID = l.ID
						s.touchLoopsUI()
					})
				}
			})
			ui.Text(l.Objective).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))

			if ov.PendingRubricCard != nil {
				s.renderRubricDistillBubble(svc, st, *ov.PendingRubricCard)
			}

			if len(ov.Metrics) > 0 {
				if compact {
					ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
						for _, m := range ov.Metrics {
							s.renderLoopMetricPill(m, l.RunCount, true)
						}
					})
				} else {
					ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Wrap(true)).Children(func() {
						for _, m := range ov.Metrics {
							s.renderLoopMetricPill(m, l.RunCount, false)
						}
					})
				}
			}

			// Sub-tabs: 建议列表 | 事实台账 | 评审规则 (RUBRIC.md) | 运行记录
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				tabBtn := func(id, label string) {
					on := st.loopSubTab == id
					s.renderProjectTabPill("ld-tab-"+id, label, 0, false, on, func() {
						st.loopSubTab = id
						s.touchLoopsUI()
					})
				}
				tabBtn("tasks", fmt.Sprintf("建议列表 (%d)", ov.SuggestionsCount))
				if len(facts) > 0 {
					tabBtn("facts", fmt.Sprintf("事实核验 (%d)", len(facts)))
				}
				tabBtn("rubric", "评审规则 (RUBRIC.md)")
				tabBtn("activity", "运行记录")
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

			switch st.loopSubTab {
			case "facts":
				s.renderLoopFactsLedger(svc, snap, l, facts)
			case "rubric":
				s.renderLoopRubricEditor(svc, st, l)
			case "activity":
				runs := snap.runsByLoop[l.ID]
				if len(runs) == 0 {
					fine("暂无巡检运行记录。")
				}
				for _, r := range runs {
					tokLbl := "0 Token"
					tokBg, tokFg := theme.SurfaceContainer, theme.Ink2
					if r.TokensUsed > 0 {
						iris := theme.Seed(theme.SeedIris)
						tokLbl = fmt.Sprintf("%d Token", r.TokensUsed)
						tokBg, tokFg = iris.Container, iris.OnContainer
					}
					ui.Row().Key("lrun-"+r.ID).Style(
						style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(10),
						style.Align(style.Center), style.Background(theme.SurfaceLowest),
						style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						bTxt, bBg, bFg := formatRunStatusBadge(r.Status)
						ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(bBg), style.NoShrink(true)).Children(func() {
							ui.Text(bTxt).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(bFg), style.SingleLine(true))
						})
						ui.Text(firstNonEmptyLoopStr(r.GateReason, r.Summary)).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1))
						ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(tokBg), style.NoShrink(true)).Children(func() {
							ui.Text(tokLbl).Style(style.Font(mono), style.FontSize(10.5), style.FontWeight(600), style.TextColor(tokFg), style.SingleLine(true))
						})
						ui.Text(r.StartedAt.Local().Format("01-02 15:04")).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
					})
				}
			default:
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					fltBtn := func(val, label string) {
						on := st.taskFilter == val
						s.renderProjectTabPill("lt-flt-"+val, label, 0, false, on, func() {
							st.taskFilter = val
							s.touchLoopsUI()
						})
					}
					fltBtn(loop.InsightActive, fmt.Sprintf("待处理 (%d)", ov.SuggestionsCount))
					fltBtn(loop.InsightResolved, fmt.Sprintf("已解决 (%d)", ov.ResolvedCount))
					fltBtn(loop.InsightDismissed, fmt.Sprintf("已归档 (%d)", ov.DismissedCount))
					fltBtn(loop.InsightSnoozed, fmt.Sprintf("已搁置 (%d)", ov.SnoozedCount))
					if ov.QueuedCount > 0 {
						fltBtn(loop.InsightQueued, fmt.Sprintf("排队中 (%d)", ov.QueuedCount))
					}
				})
				var list []loop.Insight
				if byStatus, ok := snap.insightsByLoop[l.ID]; ok {
					list = byStatus[st.taskFilter]
				}
				if len(list) == 0 {
					fine("当前筛选条件下暂无记录。")
				}
				for _, ins := range list {
					ins := ins
					pBg, pFg := priorityBadgeColors(ins.Priority)
					catLabel := formatCategoryLabel(ins.Category)
					ui.Column().Key("ld-ins-"+ins.ID).Role(ui.RoleButton).Label(ins.Title).Style(
						style.Width(style.Fill), style.Padding(12, 14), style.Radius(12), style.Gap(6),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
						style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Box().Style(style.Padding(1, 7), style.Radius(6), style.Background(pBg), style.NoShrink(true)).Children(func() {
								ui.Text(strings.ToUpper(ins.Priority)).Style(style.Font(mono), style.FontSize(10), style.FontWeight(700), style.TextColor(pFg))
							})
							ui.Text(catLabel).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
							if ins.RuleID == "ai-semantic-finding" {
								iris := theme.Seed(theme.SeedIris)
								ui.Box().Style(style.Padding(1, 7), style.Radius(6), style.Background(iris.Container), style.NoShrink(true)).Children(func() {
									ui.Text("✨ AI 语义 · 原文已核验").Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(iris.OnContainer))
								})
							}
							ui.Text(ins.Title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
							if ins.Status != loop.InsightActive {
								s.consoleQuietBtn("ld-reopen-"+ins.ID, "恢复待办", func() {
									_ = svc.Store().ReopenInsight(ins.ID)
									s.bumpLoopsRevOnUI()
									s.loopsToast("已恢复至待处理列表")
								})
							}
						})
						ui.Text(ins.Body).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.MaxLines(2))
					}).OnClick(func() {
						nav.navigate(l.ID, ins.ID)
					})
				}
			}
		})
	})
}

func (s *Shell) renderLoopFactsLedger(svc *loop.Service, snap *loopsViewSnapshot, l loop.Loop, facts []loop.Fact) {
	ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
		ui.Text("以下为本机确定性抽取器登记的结构化事实；点击「人工确认」或「标记误报」后将永久锁定该片段结论并刷新指标可信度。").Style(
			style.FontSize(12), style.TextColor(theme.Ink2),
		)
		for _, fc := range facts {
			fc := fc
			projTitle := fc.ProjectID
			if p, ok := snap.projByID[fc.ProjectID]; ok {
				projTitle = p.Title
			}
			vLabel := "自动识别"
			switch fc.Verification {
			case loop.VerifyConfirmed:
				vLabel = "✓ 已人工确认"
			case loop.VerifyRejected:
				vLabel = "✕ 已标记误报"
			case loop.VerifyCorrected:
				vLabel = "✎ 已人工修正"
			}
			pLabel := "已检出"
			if fc.Presence == loop.FactAbsent {
				pLabel = "条款缺失"
			} else if fc.Presence == loop.FactUnknown {
				pLabel = "不可读待补扫"
			}

			ui.Column().Key("fact-row-"+fc.ID).Style(
				style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(6),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
					ui.Text(fmt.Sprintf("%s / %s", projTitle, friendlyDocPath(fc.DocPath))).Style(
						style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1),
					)
					ui.Text(pLabel + " · " + vLabel).Style(style.FontSize(11), style.TextColor(theme.Ink2))
					if fc.Verification != loop.VerifyConfirmed {
						s.consoleQuietBtn("fc-ok-"+fc.ID, "✓ 人工确认", func() {
							if err := svc.Store().RecordFactDecision(fc.ID, loop.VerifyConfirmed, nil); err == nil {
								s.runLoopFromUI(svc, l.ID, func(loop.RunRecord, error) {
									s.loopsToast("已人工确认该条事实并重算指标")
								})
							}
						})
					}
					if fc.Verification != loop.VerifyRejected {
						s.consoleQuietBtn("fc-rej-"+fc.ID, "✕ 标记误报", func() {
							if err := svc.Store().RecordFactDecision(fc.ID, loop.VerifyRejected, nil); err == nil {
								s.runLoopFromUI(svc, l.ID, func(loop.RunRecord, error) {
									s.loopsToast("已标记误报并从指标中剔除")
								})
							}
						})
					}
				})
				if fc.EvidenceExcerpt != "" {
					ui.Text(fc.EvidenceExcerpt).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink2), style.MaxLines(2))
				}
			})
		}
	})
}

func (s *Shell) renderLoopRubricEditor(svc *loop.Service, st *loopsShellState, l loop.Loop) {
	draft, ok := st.rubricDrafts[l.ID]
	key := "loop:rubric:" + l.ID
	if !ok {
		draft = l.RubricMD
		st.rubricDrafts[l.ID] = draft
		s.setStr(key, &draft, draft)
	}
	semCfg := loop.EffectiveSemanticConfig(l)
	iris := theme.Seed(theme.SeedIris)

	ui.Column().Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
		ui.Row().Key("rubric-sem-bar-"+l.ID).Style(
			style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(10),
			style.Align(style.Center), style.Wrap(true),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			statusText := "✨ 按需 AI 语义审查：未开启（当前仅执行 0-Token 本地确定性规则）"
			toggleLbl := "开启 AI 语义审查"
			nextMode := loop.SemanticModeOn
			if semCfg.Enabled {
				statusText = "✨ 按需 AI 语义审查：已开启（仅对增量变更文件调用 Flash 模型，经 Go 原文哈希硬校验后入库）"
				toggleLbl = "关闭 AI 语义审查"
				nextMode = loop.SemanticModeOff
			}
			ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(2)).Children(func() {
				fg := theme.Ink
				if semCfg.Enabled {
					fg = iris.OnContainer
				}
				ui.Text(statusText).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg))
				ui.Text("提示：开启 AI 语义审查后，可在下方 RUBRIC.md 中添加「- 语义：审查对外宣传稿是否含有绝对化违禁词」定义自由核查口径。").Style(
					style.FontSize(11), style.TextColor(theme.Ink3),
				)
			})
			s.consoleQuietBtn("rubric-sem-toggle-"+l.ID, toggleLbl, func() {
				_, _ = svc.Store().UpdateLoopMeta(l.ID, func(cur *loop.Loop) error {
					cur.SemanticMode = nextMode
					return nil
				})
				s.bumpLoopsRevOnUI()
				if nextMode == loop.SemanticModeOn {
					s.loopsToast("已开启按需 AI 语义审查，点击立即巡检即可对变更文档执行核查")
				} else {
					s.loopsToast("已关闭 AI 语义审查，恢复纯确定性 0-Token 模式")
				}
			})
			if semCfg.Enabled {
				s.consoleQuietBtn("rubric-sem-clear-"+l.ID, "重扫语义缓存", func() {
					_ = svc.Store().ClearSemanticCache(l.ID)
					s.runLoopFromUI(svc, l.ID, func(rec loop.RunRecord, rerr error) {
						if rerr != nil {
							s.loopsToast(rerr.Error())
						} else {
							s.loopsToast("已完成全量语义重扫：" + rec.Summary)
						}
					})
				})
			}
		})

		if len(l.MustReport) > 0 {
			var labels []string
			for _, mr := range l.MustReport {
				labels = append(labels, loop.RuleDisplayName(mr))
			}
			ui.Text("合规底线锁定项（不可被自定义规则静默屏蔽）：" + strings.Join(labels, "、")).Style(
				style.FontSize(11.5), style.TextColor(theme.WaitFg),
			)
		}
		s.bindArea(key, &draft, func(v string) {
			st.rubricDrafts[l.ID] = v
		}).Lines(6, 12).Key("rubric-in-"+l.ID).Style(modalAreaStyle())

		ui.Row().Style(style.Justify(style.End), style.Gap(8)).Children(func() {
			s.loopsPrimaryBtn("rubric-save-"+l.ID, "保存 RUBRIC.md 规则", func() {
				val := strings.TrimSpace(s.strSig(key, &draft).Peek())
				if val == "" {
					s.loopsToast("评审规则内容不能为空")
					return
				}
				st.rubricDrafts[l.ID] = val
				_, _ = svc.Store().UpdateLoopMeta(l.ID, func(cur *loop.Loop) error {
					cur.RubricMD = val
					return nil
				})
				s.bumpLoopsRevOnUI()
				s.loopsToast("已更新 RUBRIC.md 评审规则")
			})
		})
	})
}

// ==================== INSIGHT & A/B SOLUTIONS DECISION VIEW ====================

func (s *Shell) renderLoopInsightDetailView(
	svc *loop.Service,
	st *loopsShellState,
	snap *loopsViewSnapshot,
	nav loopsNav,
	ins loop.Insight,
	compact bool,
	stackOptions bool,
) {
	pad := float32(22)
	if compact {
		pad = 12
	}
	pBg, pFg := priorityBadgeColors(ins.Priority)
	catLabel := formatCategoryLabel(ins.Category)

	sv := ui.ScrollView().Key("ins-det-sv-"+ins.ID).TrackScroll(s.consoleScrollState("loops:ins:"+ins.ID)).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	)
	sv.Children(func() {
		ui.Column().Style(
			style.Width(style.Fill), style.MaxWidth(960), style.Margin(0, style.AutoMargin),
			style.Padding(pad, pad, 36, pad), style.Gap(14),
		).Children(func() {
			// Status Banner for resolved / dismissed / snoozed insights (especially useful on torn-out cards!)
			if ins.Status != loop.InsightActive {
				statusLabel := "已归档"
				if ins.Status == loop.InsightResolved {
					statusLabel = "✓ 已解决"
				} else if ins.Status == loop.InsightSnoozed {
					statusLabel = "⏸ 已搁置（暂不处理）"
				}
				ui.Row().Key("ins-status-banner-"+ins.ID).Style(
					style.Width(style.Fill), style.Padding(8, 12), style.Radius(10), style.Gap(8),
					style.Align(style.Center), style.Background(theme.SurfaceContainer),
				).Children(func() {
					ui.Text("当前状态：" + statusLabel).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1))
					s.consoleQuietBtn("ins-banner-reopen-"+ins.ID, "恢复待办", func() {
						_ = svc.Store().ReopenInsight(ins.ID)
						s.bumpLoopsRevOnUI()
						s.loopsToast("已恢复至待处理状态")
					})
				})
			}

			// Header Badges + Taste Controls
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(pBg), style.NoShrink(true)).Children(func() {
					ui.Text(strings.ToUpper(ins.Priority)).Style(style.Font(mono), style.FontSize(10.5), style.FontWeight(700), style.TextColor(pFg))
				})
				ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(theme.SurfaceContainer), style.NoShrink(true)).Children(func() {
					ui.Text(catLabel).Style(style.FontSize(11), style.TextColor(theme.Ink2))
				})
				if ins.RuleID == "ai-semantic-finding" {
					iris := theme.Seed(theme.SeedIris)
					ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(iris.Container), style.NoShrink(true)).Children(func() {
						ui.Text("✨ AI 语义 · 原文已核验").Style(style.FontSize(11), style.FontWeight(600), style.TextColor(iris.OnContainer))
					})
				}
				ui.Box().Style(style.Grow(1))

				likeLbl := "赞同"
				if ins.Liked {
					likeLbl = "♥ 已赞同"
				}
				s.consoleQuietBtn("ins-like-"+ins.ID, likeLbl, func() {
					_, _ = svc.Store().ToggleInsightLike(ins.ID)
					s.bumpLoopsRevOnUI()
				})
				if ins.Status == loop.InsightActive {
					s.consoleQuietBtn("ins-arch-btn-"+ins.ID, "归档 ▾", func() {
						if st.archiveMenuInsightID == ins.ID {
							st.archiveMenuInsightID = ""
						} else {
							st.archiveMenuInsightID = ins.ID
						}
						s.touchLoopsUI()
					})
				}
				if !compact {
					s.renderTearOutBtn(spatialLoopInsight+":"+ins.ID, "ins-tear-"+ins.ID)
				}
			})

			// 4-Bucket Taste Dismissal Bar
			if st.archiveMenuInsightID == ins.ID && ins.Status == loop.InsightActive {
				ui.Row().Key("ins-arch-bar-"+ins.ID).Style(
					style.Width(style.Fill), style.Padding(8, 12), style.Radius(10), style.Gap(8),
					style.Align(style.Center), style.Wrap(true), style.Background(theme.SurfaceContainer),
				).Children(func() {
					ui.Text("选择归档原因（用于训练巡检品味）：").Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
					archChoice := func(reason, label string) {
						s.consoleQuietBtn("arch-"+reason, label, func() {
							card, _ := svc.Store().DismissInsight(ins.ID, reason, ins.RuleID, "")
							st.archiveMenuInsightID = ""
							if nav.sc.f == nil && !nav.sc.alone {
								nav.navigate(ins.LoopID, "")
							} else {
								s.bumpLoopsRevOnUI()
							}
							if card != nil {
								s.loopsToast("已触发 RUBRIC.md 规则提炼建议气泡")
							} else if reason == loop.SignalNotNow {
								s.loopsToast("已搁置该条建议，可在「已搁置」筛选下随时恢复")
							} else {
								s.loopsToast("已归档该条建议")
							}
						})
					}
					archChoice(loop.SignalNotImportant, "不重要 / 风格不符")
					archChoice(loop.SignalFactWrong, "事实提取有误")
					archChoice(loop.SignalAlreadyKnown, "已知问题")
					archChoice(loop.SignalNotNow, "暂不处理")
				})
			}

			ui.Text(ins.Title).Style(style.FontSize(18), style.FontWeight(700), style.TextColor(theme.Ink))
			ui.Text(ins.Body).Style(style.FontSize(13.5), style.TextColor(theme.Ink))

			// Inline Grounded Citation Chips (clean rounded cards so wrapped citations never look bloated!)
			if len(ins.Evidence) > 0 {
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for i, ev := range ins.Evidence {
						ev := ev
						idx := i + 1
						ui.Row().Key(fmt.Sprintf("cite-chip-%s-%d", ins.ID, idx)).Role(ui.RoleButton).Style(
							style.Padding(4, 10), style.Radius(8), style.Gap(5), style.Align(style.Center),
							style.Background(theme.SurfaceContainer), style.Cursor(style.CursorPointer),
						).Children(func() {
							ui.Text(fmt.Sprintf("[%d] %s / %s", idx, ev.ProjectTitle, friendlyDocPath(ev.LocatorLabel))).Style(
								style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink2),
							)
						}).OnClick(func() {
							st.insightSubTab = "evidence"
							s.touchLoopsUI()
						})
					}
				})
			}

			// Sub-tabs: 对比方案 | 调查时间线 | 原始证据
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				subTab := func(id, label string) {
					s.renderProjectTabPill("ins-st-"+id, label, 0, false, st.insightSubTab == id, func() {
						st.insightSubTab = id
						s.touchLoopsUI()
					})
				}
				subTab("solutions", fmt.Sprintf("对比方案 (%d)", len(ins.Solutions)))
				subTab("timeline", "调查时间线")
				subTab("evidence", fmt.Sprintf("原始证据 (%d)", len(ins.Evidence)))
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

			switch st.insightSubTab {
			case "timeline":
				ui.Column().Style(
					style.Width(style.Fill), style.Padding(12, 14), style.Radius(12),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.LineHeight(1.55),
				).Children(func() {
					markdown.View(ins.TimelineMD, s.markdownOpts())
				})
			case "evidence":
				for i, ev := range ins.Evidence {
					ev := ev
					badgeTxt := "SHA-256 已核验"
					badgeCol := theme.Seed(theme.SeedMoss).Primary
					if ev.State == "unreadable" {
						badgeTxt = "不可读待补扫"
						badgeCol = theme.WaitFg
					} else if ev.State != "" && ev.State != "current" {
						badgeTxt = "源文件已变更"
						badgeCol = theme.WaitFg
					}
					ui.Column().Key("ev-card-"+ev.ID).Style(
						style.Width(style.Fill), style.Padding(12, 14), style.Radius(12), style.Gap(6),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Text(fmt.Sprintf("证据 #%d · %s / %s", i+1, ev.ProjectTitle, friendlyDocPath(ev.LocatorLabel))).Style(
								style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1),
							)
							ui.Text(badgeTxt).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(badgeCol), style.NoShrink(true))
						})
						ui.Box().Style(style.Width(style.Fill), style.Padding(8, 10), style.Radius(8), style.Background(theme.Surface)).Children(func() {
							ui.Text(ev.Excerpt).Style(style.Font(mono), style.FontSize(12), style.TextColor(theme.Ink))
						})
					})
				}
			default:
				if stackOptions {
					ui.Column().Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
						for _, sol := range ins.Solutions {
							s.renderSolutionOptionCard(svc, st, snap, nav, sol)
						}
					})
				} else {
					ui.Row().Style(style.Width(style.Fill), style.Gap(14), style.Align(style.Stretch)).Children(func() {
						for _, sol := range ins.Solutions {
							s.renderSolutionOptionCard(svc, st, snap, nav, sol)
						}
					})
				}
			}
		})
	})
}

func (s *Shell) renderSolutionOptionCard(svc *loop.Service, st *loopsShellState, snap *loopsViewSnapshot, nav loopsNav, sol loop.Solution) {
	accent := theme.Seed(theme.SeedTeal)
	borderCol := theme.Line
	if sol.Recommended {
		borderCol = accent.Primary
	}

	proposeOnly := false
	if sol.TargetProjectID != "" {
		if p, ok := snap.projByID[sol.TargetProjectID]; ok {
			proposeOnly = p.ProposeOnSave
		}
	}

	ui.Column().Key("sol-card-"+sol.ID).Style(
		style.Grow(1), style.MinWidth(260), style.Padding(14, 16), style.Radius(14), style.Gap(10),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(borderCol),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			hdr := "备选方案 " + sol.Label
			bg, fg := theme.SurfaceContainer, theme.Ink2
			if sol.Recommended {
				hdr = "★ 推荐方案 " + sol.Label
				bg, fg = accent.Container, accent.OnContainer
			}
			ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(bg), style.NoShrink(true)).Children(func() {
				ui.Text(hdr).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(fg), style.SingleLine(true))
			})
			ui.Text(fmt.Sprintf("改动：%s · 风险：%s", formatScopeLabel(sol.Scope), formatRiskLabel(sol.Risk))).Style(
				style.FontSize(11), style.TextColor(theme.Ink3),
			)
			if sol.Rev > 1 {
				ui.Text(fmt.Sprintf("v%d", sol.Rev)).Style(style.Font(mono), style.FontSize(11), style.FontWeight(600), style.TextColor(accent.Primary))
			}
		})

		ui.Text(sol.Title).Style(style.FontSize(14.5), style.FontWeight(700), style.TextColor(theme.Ink))
		ui.Text(sol.Summary).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
		if sol.ValueHypothesis != "" {
			ui.Text("预期收益：" + sol.ValueHypothesis).Style(style.FontSize(11.5), style.TextColor(accent.Primary))
		}

		// Action Row placed above SpecMD/Diff so buttons align across Option A/B and stay above the fold on 400x640 cards!
		ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
			s.consoleQuietBtn("sol-edit-"+sol.ID, "编辑方案", func() {
				st.editingSolID = sol.ID
				st.editingSolSurface = nav.surfaceKey()
				st.editSolTitleDraft = sol.Title
				st.editSolSummaryDraft = sol.Summary
				st.editSolSpecDraft = sol.SpecMD
				st.editSolFileDraft = sol.DraftContent
				s.setStr("loops:es:title", &st.editSolTitleDraft, sol.Title)
				s.setStr("loops:es:sum", &st.editSolSummaryDraft, sol.Summary)
				s.setStr("loops:es:spec", &st.editSolSpecDraft, sol.SpecMD)
				s.setStr("loops:es:file", &st.editSolFileDraft, sol.DraftContent)
				s.touchLoopsUI()
			})
			s.consoleQuietBtn("sol-copy-"+sol.ID, "复制行动包", func() {
				_ = s.CopySolutionActionPack(sol.ID)
			})
			s.consoleQuietBtn("sol-thread-"+sol.ID, "转入会话", func() {
				_ = s.HandoffSolutionToThread(sol.ID)
			})
			startFn := func() {
				cs, err := svc.StartSolution(sol.ID)
				if err != nil {
					s.loopsToast(err.Error())
				} else {
					s.StageChangeSetCandidates(cs)
					s.loopsToast("已生成待审变更与候选修订，可在下方或直接进入编辑器预览晋升")
				}
				s.bumpLoopsRevOnUI()
			}
			if sol.LatestChangeSet == nil {
				s.loopsPrimaryBtn("sol-start-"+sol.ID, "生成待审变更", startFn)
			} else {
				s.consoleQuietBtn("sol-start-"+sol.ID, "重新生成草稿", startFn)
			}
		})

		ui.Column().Style(
			style.Width(style.Fill), style.Padding(8, 12), style.Radius(8),
			style.Background(theme.Surface), style.LineHeight(1.5),
		).Children(func() {
			markdown.View(sol.SpecMD, s.markdownOpts())
		})

		// Inline Staged ChangeSet ("Business PR") with Red/Green Syntax-Highlighted Diff & Read-Only Proposal Awareness!
		if cs := sol.LatestChangeSet; cs != nil {
			ui.Column().Key("cs-box-"+cs.ID).Style(
				style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(8),
				style.Background(theme.SurfaceContainer), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
					ui.Text(fmt.Sprintf("待审变更集 #%d · %s", cs.Rev, formatChangeSetStatusLabel(cs.Status))).Style(
						style.FontSize(12), style.FontWeight(700), style.TextColor(theme.Ink), style.Grow(1),
					)
					if cs.Status == loop.ChangeSetInReview || cs.Status == loop.ChangeSetStale {
						hasFileDiff := false
						for _, it := range cs.Items {
							if (it.ProposedContent != "" || it.EditOpsJSON != "") && it.TargetPath != "" {
								hasFileDiff = true
								break
							}
						}
						if hasFileDiff {
							applyLbl := "确认采纳修订"
							if proposeOnly {
								applyLbl = "提交修订提案"
							}
							s.loopsPrimaryBtn("cs-apply-"+cs.ID, applyLbl, func() {
								if err := s.ApplyOrProposeChangeSet(cs.ID); err != nil {
									s.loopsToast(err.Error())
								}
							})
						}
					} else if cs.Status == loop.ChangeSetProposed {
						s.KickAllPendingLoopProposals(false)
						s.consoleQuietBtn("cs-prop-sync-"+cs.ID, "刷新审批状态", func() {
							s.KickAllPendingLoopProposals(true)
							s.loopsToast("已向团队项目同步最新提案审批结果")
						})
					} else if cs.Status == loop.ChangeSetRejected || cs.Status == loop.ChangeSetWithdrawn || cs.Status == loop.ChangeSetPartiallyApplied {
						s.loopsPrimaryBtn("cs-repropose-"+cs.ID, "基于最新版重新生成提案", func() {
							nextCS, err := svc.ReproposeChangeSet(cs.ID)
							if err != nil {
								s.loopsToast(err.Error())
								return
							}
							s.StageChangeSetCandidates(nextCS)
							s.bumpLoopsRevOnUI()
							s.loopsToast("已基于最新文件内容生成新一版待审变更，可修改后重新提交提案")
						})
					}
				})

				if cs.Status == loop.ChangeSetRejected || cs.Status == loop.ChangeSetWithdrawn || cs.Status == loop.ChangeSetPartiallyApplied {
					bannerMsg := "该修订提案已被团队管理员驳回。你可以点击上方「编辑方案」微调草稿后，重新生成并提交新一轮提案，或归档此建议。"
					if cs.Status == loop.ChangeSetWithdrawn {
						bannerMsg = "该修订提案已被撤回。如需继续推进，可基于最新版重新生成并提交提案。"
					} else if cs.Status == loop.ChangeSetPartiallyApplied {
						bannerMsg = "该变更集中部分文件提案已合入，另有部分提案被驳回。可针对未合入项重新生成提案。"
					}
					ui.Box().Key("cs-rej-banner-"+cs.ID).Style(
						style.Width(style.Fill), style.Padding(8, 10), style.Radius(8),
						style.Background(theme.ErrBg.Alpha(0.45)),
					).Children(func() {
						ui.Text(bannerMsg).Style(style.FontSize(11.5), style.TextColor(theme.ErrFg))
					})
				}

				for _, it := range cs.Items {
					it := it
					ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
						ui.Text(friendlyDocPath(it.Title)).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1))
						if it.TargetPath != "" && (it.ProposedContent != "" || it.EditOpsJSON != "") {
							openEditorLbl := "在预览器中审阅候选 ↗"
							if it.Kind == loop.DeliverStudioPatch || strings.Contains(filepath.ToSlash(it.TargetPath), "project/pages/") || strings.HasSuffix(strings.ToLower(it.TargetPath), "workbook.xlsx") {
								openEditorLbl = "在 Studio 中审阅候选 ↗"
							}
							s.consoleQuietBtn("cs-open-ed-"+it.ID, openEditorLbl, func() {
								if err := s.OpenChangeItemInPreviewOrStudio(*cs, it); err != nil {
									s.loopsToast(err.Error())
								}
							})
						}
						if it.ProposalID != "" {
							propBadge := "提案 #" + it.ProposalID + " · 待审批"
							propColor := accent.Primary
							decMeta := ""
							if it.DecidedBy != "" {
								decMeta = " · " + it.DecidedBy
							}
							if it.DecidedAt != nil && !it.DecidedAt.IsZero() {
								decMeta += " · " + it.DecidedAt.Local().Format("01-02 15:04")
							}
							switch it.State {
							case "applied":
								propBadge = "✓ 提案 #" + it.ProposalID + " 已合入" + decMeta
								propColor = theme.OkFg
							case "rejected":
								propBadge = "✕ 提案 #" + it.ProposalID + " 被驳回" + decMeta
								propColor = theme.ErrFg
							case "withdrawn":
								propBadge = "↩ 提案 #" + it.ProposalID + " 已撤回" + decMeta
								propColor = theme.WaitFg
							}
							ui.Text(propBadge).Style(style.Font(mono), style.FontSize(11), style.FontWeight(600), style.TextColor(propColor))
							if it.ProjectID != "" {
								s.consoleQuietBtn("cs-prop-jump-"+it.ID, "查看项目提案 ↗", func() {
									s.console.activeProjectID = it.ProjectID
									cpUI(s).rightTab = "files"
									s.consoleSwitchView(cViewProjectDetail)
									s.invalidate()
								})
							}
						}
					})
					if it.DiffPreview != "" {
						s.renderSyntaxUnifiedDiff("diff-"+it.ID, it.DiffPreview)
					} else if it.CopyPackMD != "" {
						ui.Column().Style(
							style.Width(style.Fill), style.Padding(8, 10), style.Radius(8),
							style.Background(theme.SurfaceLowest), style.MaxHeight(200),
						).Children(func() {
							markdown.View(firstRunesLoop(it.CopyPackMD, 600), s.markdownOpts())
						})
					}
				}
			})
		}
	})
}

// renderSyntaxUnifiedDiff renders a scrollable, dual-theme red/green syntax-highlighted unified diff box.
func (s *Shell) renderSyntaxUnifiedDiff(key, diffText string) {
	moss := theme.Seed(theme.SeedMoss)
	lines := strings.Split(strings.TrimRight(diffText, "\n"), "\n")

	ui.ScrollView().Key(key+"-sv").Style(
		style.Width(style.Fill), style.MaxHeight(240), style.Radius(8),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(6, 0), style.Gap(1)).Children(func() {
			for idx, ln := range lines {
				rowBg := style.Transparent
				txtFg := theme.Ink
				switch {
				case strings.HasPrefix(ln, "<<<<<<<") || strings.HasPrefix(ln, "|||||||") || strings.HasPrefix(ln, "=======") || strings.HasPrefix(ln, ">>>>>>>"):
					rowBg = theme.WaitBg
					txtFg = theme.WaitFg
				case strings.HasPrefix(ln, "--- ") || strings.HasPrefix(ln, "+++ ") || strings.HasPrefix(ln, "@@ "):
					rowBg = theme.SurfaceContainer
					txtFg = theme.Ink2
				case strings.HasPrefix(ln, "+"):
					rowBg = moss.Container.Alpha(0.45)
					txtFg = moss.OnContainer
				case strings.HasPrefix(ln, "-"):
					rowBg = theme.ErrBg.Alpha(0.55)
					txtFg = theme.ErrFg
				}
				ui.Box().Key(fmt.Sprintf("%s-L%d", key, idx)).Style(
					style.Width(style.Fill), style.Padding(2, 10), style.Background(rowBg),
				).Children(func() {
					ui.Text(ln).Style(style.Font(mono), style.FontSize(11), style.TextColor(txtFg))
				})
			}
		})
	})
}

// ==================== RIGHT-HAND CONTEXT-AWARE CO-PILOT DRAWER ====================

func (s *Shell) renderLoopsCopilotDrawer(svc *loop.Service, st *loopsShellState, snap *loopsViewSnapshot, nav loopsNav) {
	accent := theme.Seed(theme.SeedTeal)
	activeLoopID, activeInsightID := nav.activeIDs()

	ctxChip := "全局 Loops 总览"
	if activeInsightID != "" {
		if ins, ok := snap.insightsByID[activeInsightID]; ok {
			ctxChip = "当前建议：" + firstRunesLoop(ins.Title, 18)
		}
	} else if activeLoopID != "" {
		if l, ok := snap.loopsByID[activeLoopID]; ok {
			ctxChip = l.Icon + " " + firstRunesLoop(l.Title, 18)
		}
	}

	ui.Column().Key("loops-copilot").Style(
		style.Width(320), style.NoShrink(true), style.Height(style.Fill), style.MinHeight(0),
		style.Background(theme.SurfaceLowest),
	).Children(func() {
		ui.Row().Style(style.Height(42), style.Padding(0, 14), style.Align(style.Center), style.Gap(6), style.NoShrink(true)).Children(func() {
			ui.Icon(lucide.Sparkles()).Style(style.FontSize(14), style.TextColor(accent.Primary), style.NoShrink(true))
			ui.Text("Loops 副驾").Style(style.FontSize(13), style.FontWeight(700), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
		})
		ui.Box().Style(style.Margin(0, 12), style.Padding(4, 10), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
			ui.Text("📌 " + ctxChip).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.OnContainer), style.SingleLine(true))
		})

		sv := ui.ScrollView().Key("loops-cp-sv").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0))
		sv.Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(12), style.Gap(8)).Children(func() {
				if len(st.copilotLog) == 0 {
					ui.Text("你可以直接在这里输入指令：\n• 输入一句话创建新的跨项目巡检 Loop\n• 查看某条建议时说「方案 A 补充…」或「把 X 改为 Y」修订草稿\n• 说「规则加上：忽略…」直接追加到当前 Loop 的 RUBRIC.md").Style(
						style.FontSize(12), style.TextColor(theme.Ink2),
					)
				}
				for idx, msg := range st.copilotLog {
					bg := theme.Surface
					if msg.Role == "user" {
						bg = theme.SurfaceContainer
					}
					ui.Column().Key(fmt.Sprintf("cp-msg-%d", idx)).Style(
						style.Width(style.Fill), style.Padding(8, 10), style.Radius(10), style.Background(bg),
					).Children(func() {
						ui.Text(msg.Text).Style(style.FontSize(12), style.TextColor(theme.Ink))
					})
				}
			})
		})

		submitCopilot := func() {
			inSig := s.strSig("loops:cp:in", &st.copilotInput)
			text := strings.TrimSpace(inSig.Peek())
			if text == "" {
				return
			}
			inSig.Set("")
			st.copilotInput = ""
			st.copilotLog = append(st.copilotLog, loopsCopilotMsg{Role: "user", Text: text, At: time.Now().Format("15:04")})
			reply := s.executeLoopsCopilotInstruction(svc, st, snap, nav, text)
			st.copilotLog = append(st.copilotLog, loopsCopilotMsg{Role: "assistant", Text: reply, At: time.Now().Format("15:04")})
			s.bumpLoopsRevOnUI()
		}

		ui.Column().Style(style.Width(style.Fill), style.Padding(10, 12), style.Gap(6), style.NoShrink(true)).Children(func() {
			s.bindInput("loops:cp:in", &st.copilotInput, nil).
				Placeholder("向 Loops 副驾下达指令…").
				OnSubmit(submitCopilot).Key("loops-cp-input").Style(style.Width(style.Fill), s.consoleInputStyle())
			ui.Row().Style(style.Justify(style.End)).Children(func() {
				s.loopsPrimaryBtn("loops-cp-send", "执行", submitCopilot)
			})
		})
	})
}

var copilotReplaceRE = regexp.MustCompile(`(?:把|将)\s*[「"']?([^」"'\s]+)[」"']?\s*(?:改成|改为|替换为)\s*[「"']?([^」"'\s，。]+)[」"']?`)

func (s *Shell) executeLoopsCopilotInstruction(svc *loop.Service, st *loopsShellState, snap *loopsViewSnapshot, nav loopsNav, text string) string {
	activeLoopID, activeInsightID := nav.activeIDs()
	lower := strings.ToLower(strings.TrimSpace(text))

	// 1. Rubric rule additions take priority anywhere inside an active Loop (even if an Insight is open!)
	targetLoopID := activeLoopID
	if targetLoopID == "" && activeInsightID != "" {
		if ins, ok := snap.insightsByID[activeInsightID]; ok {
			targetLoopID = ins.LoopID
		}
	}
	if targetLoopID != "" && (strings.Contains(text, "规则") || strings.HasPrefix(text, "忽略") || strings.Contains(lower, "rubric")) {
		l, err := svc.Store().UpdateLoopMeta(targetLoopID, func(cur *loop.Loop) error {
			line := strings.TrimSpace(text)
			if !strings.HasPrefix(line, "-") {
				line = "- " + line
			}
			cur.RubricMD = strings.TrimSpace(cur.RubricMD) + "\n" + line
			return nil
		})
		if err == nil {
			delete(st.rubricDrafts, l.ID)
			return fmt.Sprintf("已将该条偏好追加至「%s」的 RUBRIC.md 评审规则中。", l.Title)
		}
	}

	// 2. Questions ("为什么？" / "什么意思") while viewing an Insight answer from verified Evidence WITHOUT mutating DraftContent (L-24)!
	isQuestion := strings.HasSuffix(text, "?") || strings.HasSuffix(text, "？") ||
		strings.Contains(text, "为什么") || strings.Contains(text, "什么意思") || strings.Contains(text, "怎么回事")
	if activeInsightID != "" && isQuestion {
		if ins, ok := snap.insightsByID[activeInsightID]; ok {
			var cites []string
			for i, ev := range ins.Evidence {
				cites = append(cites, fmt.Sprintf("[%d] %s / %s：%s", i+1, ev.ProjectTitle, ev.LocatorLabel, ev.Excerpt))
			}
			return fmt.Sprintf("【证据溯源说明】%s\n%s", ins.Body, strings.Join(cites, "\n"))
		}
	}

	// 3. Explicit Loop creation intent ("新建 Loop..." / "创建巡检...") even when viewing a Loop/Insight
	isExplicitCreate := strings.HasPrefix(text, "新建") || strings.HasPrefix(text, "创建") || strings.Contains(text, "单独建一个")
	if !isExplicitCreate && activeInsightID != "" {
		if ins, err := svc.EnsureSolutions(activeInsightID); err == nil && len(ins.Solutions) > 0 {
			targetSol := ins.Solutions[0]
			if strings.Contains(strings.ToUpper(text), "方案 B") || strings.Contains(strings.ToUpper(text), "方案B") || strings.Contains(lower, "option b") {
				if len(ins.Solutions) > 1 {
					targetSol = ins.Solutions[1]
				}
			}
			newSpec := targetSol.SpecMD + "\n- **副驾修订要求**：" + text
			newDraft := targetSol.DraftContent
			if newDraft != "" {
				if m := copilotReplaceRE.FindStringSubmatch(text); len(m) == 3 && strings.Contains(newDraft, m[1]) {
					newDraft = strings.ReplaceAll(newDraft, m[1], m[2])
				} else if !strings.HasSuffix(strings.ToLower(targetSol.TargetPath), ".json") {
					newDraft = strings.TrimRight(newDraft, "\n") + "\n\n> 补充条款说明：" + text + "\n"
				}
			}
			updated, rerr := svc.Store().ReviseSolution(targetSol.ID, "", targetSol.Summary+"（已按副驾指令微调）", newSpec, newDraft, "", "human")
			if rerr == nil {
				if cs, serr := svc.StartSolution(updated.ID); serr == nil {
					s.StageChangeSetCandidates(cs)
				}
				return fmt.Sprintf("已将你的修改要求写入【方案 %s】（升级至 v%d），并刷新了下方待审变更预览。", updated.Label, updated.Rev)
			}
		}
	}

	// 4. Re-run current Loop (via runLoopFromUI so LLM semantic passes never freeze the UI thread!)
	if targetLoopID != "" && (strings.Contains(text, "巡检") || strings.Contains(text, "重跑")) && !isExplicitCreate {
		s.runLoopFromUI(svc, targetLoopID, func(rec loop.RunRecord, rerr error) {
			if rerr != nil {
				s.loopsToast(rerr.Error())
			} else {
				s.loopsToast("已完成巡检：" + rec.Summary)
			}
		})
		return "已启动巡检，正在核查增量变更文档与指标…"
	}

	// 5. Create a new cross-project Loop from explicit natural-language inspection instruction
	hasInspectIntent := isExplicitCreate ||
		strings.Contains(text, "检查") || strings.Contains(text, "核查") ||
		strings.Contains(text, "监控") || strings.Contains(text, "审查") ||
		strings.Contains(text, "巡检") || strings.Contains(text, "预警") ||
		strings.Contains(lower, "check") || strings.Contains(lower, "audit") || strings.Contains(lower, "monitor")
	if !hasInspectIntent {
		return "你可以直接输入明确的巡检指令，例如：\n• 「新建巡检：核查合同违约责任上限与续签窗口」\n• 在建议详情页输入「方案 A 把 X 改为 Y」修订草稿\n• 输入「规则加上：忽略…」写入当前 Loop 的 RUBRIC.md"
	}

	draft, mdefs := loop.SynthesizeCustomLoopFromPrompt(text)
	if st.filterProjectID != "" {
		draft.ProjectIDs = []string{st.filterProjectID}
	} else if len(snap.nonVaultProjects) == 1 {
		draft.ProjectIDs = []string{snap.nonVaultProjects[0].ID}
	}
	draft.SemanticMode = loop.DefaultSemanticMode(draft.ProjectIDs, snap.projects)
	var specs []loop.MetricSpec
	for _, d := range mdefs {
		specs = append(specs, loop.MetricSpec{Def: d})
	}
	created, err := svc.Store().CreateLoop(draft, specs)
	if err != nil {
		return "执行失败：" + err.Error()
	}
	nav.navigate(created.ID, "")
	s.runLoopFromUI(svc, created.ID, func(rec loop.RunRecord, rerr error) {
		if rerr != nil {
			s.loopsToast(rerr.Error())
		} else {
			s.loopsToast(rec.Summary)
		}
	})
	modeDesc := "0-Token 确定性规则模式"
	if created.SemanticMode == loop.SemanticModeOn {
		modeDesc = "按需 AI 语义审查已开启"
	}
	return fmt.Sprintf("已为你创建巡检「%s %s」（%s）并启动首轮基线体检。", created.Icon, created.Title, modeDesc)
}

func (s *Shell) loopBgCtx() (ctx interface {
	Deadline() (time.Time, bool)
	Done() <-chan struct{}
	Err() error
	Value(any) any
}) {
	return s.activeCtxOrBg()
}

func (s *Shell) activeCtxOrBg() interface {
	Deadline() (time.Time, bool)
	Done() <-chan struct{}
	Err() error
	Value(any) any
} {
	return emptyBgCtx{}
}

type emptyBgCtx struct{}

func (emptyBgCtx) Deadline() (time.Time, bool) { return time.Time{}, false }
func (emptyBgCtx) Done() <-chan struct{}       { return nil }
func (emptyBgCtx) Err() error                  { return nil }
func (emptyBgCtx) Value(any) any               { return nil }

// ==================== COMPACT 400x640 SHELL & SINGLE-CARD TEAR-OUT ====================

func (s *Shell) renderLoopsCompactShell(
	svc *loop.Service,
	st *loopsShellState,
	snap *loopsViewSnapshot,
	nav loopsNav,
	lk theme.Look,
) {
	activeLoopID, activeInsightID := nav.activeIDs()

	ui.Column().Key("loops-compact").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.Grow(1), style.MinHeight(0),
		style.Background(theme.Surface),
	).Children(func() {
		ui.Row().Style(
			style.Height(42), style.Width(style.Fill), style.Padding(0, 12),
			style.Align(style.Center), style.Gap(6), style.NoShrink(true),
		).Children(func() {
			if activeInsightID != "" {
				s.consoleQuietBtn("lc-back-ins", "← 返回", func() {
					nav.navigate(activeLoopID, "")
				})
			} else if activeLoopID != "" {
				s.consoleQuietBtn("lc-back-loop", "← Loops", func() {
					nav.navigate("", "")
				})
			} else {
				ui.Text(fmt.Sprintf("巡检总览 (%d)", len(snap.overviews))).Style(
					style.FontSize(13.5), style.FontWeight(700), style.TextColor(theme.Ink), style.SingleLine(true),
				)
			}
			ui.Box().Style(style.Grow(1))
			s.consoleQuietBtn("lc-new", "+ 新建", func() {
				s.openAddLoopModalForSurface("", nav.surfaceKey())
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
		s.renderLoopsMainStage(svc, st, snap, nav, lk, true, true)
	})
}

func (s *Shell) renderSpatialLoopInsightCard(insightID string) {
	svc := s.LoopsService()
	if svc == nil {
		fine("Loops 服务未就绪。")
		return
	}
	snap := s.getLoopsSnapshot()
	ins, ok := snap.insightsByID[insightID]
	if !ok {
		var err error
		ins, err = svc.Store().GetInsight(insightID)
		if err != nil {
			fine("该条巡检建议已删除或不存在。")
			return
		}
	}
	st := s.loopsState()
	sc := s.captureSpatialScope()
	sc.alone = true
	nav := s.newLoopsNav(sc, false)

	s.consoleModalRoot("loop-ins-card-root-"+insightID, ui.Column().Key("loop-ins-card-root-"+insightID).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.Grow(1), style.MinHeight(0),
		style.Position(style.Relative), modalHostStyle(),
	), func() {
		s.renderLoopInsightDetailView(svc, st, snap, nav, ins, true, true)
		if st.editingSolID != "" && (st.editingSolSurface == "" || st.editingSolSurface == nav.surfaceKey()) {
			s.renderEditSolutionModal(svc, st)
		}
	})
}

// ==================== PROJECT IN-FRAME LOOPS TAB ====================

func (s *Shell) renderClaudeProjectLoopsTab(p memory.ProjectMeta) {
	if !s.isLoopsEnabled() {
		fine("Loops 模组已禁用。")
		return
	}
	svc := s.LoopsService()
	if svc == nil {
		fine("Loops 未启用。")
		return
	}
	st := s.loopsState()
	snap := s.getLoopsSnapshot()
	nav := s.newLoopsNav(spatialScope{s: s}, true)

	var overviews []loop.LoopOverview
	for _, ov := range snap.overviews {
		if pr, ok := snap.projByID[p.ID]; ok {
			if ov.Loop.CoversProjectRef(pr) {
				overviews = append(overviews, ov)
			}
		} else if ov.Loop.CoversProject(p.ID) {
			overviews = append(overviews, ov)
		}
	}
	projNames := map[string]string{}
	for _, pr := range snap.projects {
		projNames[pr.ID] = pr.Title
	}

	sv := ui.ScrollView().Key("cp-loops-sv-"+p.ID).TrackScroll(s.consoleScrollState("cp-loops:"+p.ID)).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	)
	sv.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(12, 14, 24, 14), style.Gap(12)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				ui.Text("覆盖本项目的巡检 Loops").Style(style.FontSize(13), style.FontWeight(700), style.TextColor(theme.Ink), style.Grow(1))
				s.consoleQuietBtn("cp-lp-new-"+p.ID, "+ 新建项目 Loop", func() {
					// Switch to Loops board workspace AND open the Add Loop modal pre-scoped to p.ID (zero dead click!)
					s.openModuleBoardPage(loopsModuleID, loopsPageID)
					s.openAddLoopModal(p.ID)
				})
				s.consoleQuietBtn("cp-lp-all-"+p.ID, "打开 Loops 总览 ↗", func() {
					st.filterProjectID = p.ID
					st.setActiveIDs("", "")
					s.openModuleBoardPage(loopsModuleID, loopsPageID)
					s.bumpLoopsRevOnUI()
				})
			})
			if len(overviews) == 0 {
				fine("当前尚无覆盖此项目的巡检 Loop，可点击右上角「+ 新建项目 Loop」一键启用。")
			}
			for _, ov := range overviews {
				s.renderLoopOverviewCard(svc, st, nav, ov, projNames, len(snap.nonVaultProjects), true)
			}
		})
	})
}

// ==================== ADD LOOP / EDIT SOLUTION / ADD METRIC MODALS ====================

func (s *Shell) openAddLoopModal(preselectProjectID string) {
	s.openAddLoopModalForSurface(preselectProjectID, "board")
}

func (s *Shell) openAddLoopModalForSurface(preselectProjectID, surfaceKey string) {
	st := s.loopsState()
	snap := s.getLoopsSnapshot()
	if preselectProjectID == "" {
		preselectProjectID = st.filterProjectID
	}
	if preselectProjectID == "" && len(snap.nonVaultProjects) == 1 {
		preselectProjectID = snap.nonVaultProjects[0].ID
	}
	st.addModalOpen = true
	st.addModalSurface = surfaceKey
	st.addManualMode = false
	st.addSchedulePreset = "workday_morning"
	st.addSemanticChoice = ""
	st.addConfirmScopeGate = false
	st.addIconDraft = "🔄"
	st.addDomainDraft = ""
	st.addPackIDDraft = ""
	st.addTemplateIDDraft = ""
	st.addPackVerDraft = ""
	st.addRubricDraft = ""
	st.addMustReportDraft = nil
	st.addMetricsDraft = nil
	st.addTitleDraft = ""
	st.addObjectiveDraft = ""
	s.setStr("loops:add:title", &st.addTitleDraft, "")
	s.setStr("loops:add:obj", &st.addObjectiveDraft, "")
	st.addSelectedProjs = map[string]bool{}
	if preselectProjectID != "" {
		st.addScopeAll = false
		st.addSelectedProjs[preselectProjectID] = true
	} else {
		st.addScopeAll = true
	}
	s.touchLoopsUI()
}

func (s *Shell) renderSchedulePresetSelector(keyPrefix, current string, onPick func(string)) {
	presets := []struct {
		id    string
		label string
	}{
		{"workday_morning", "工作日早间"},
		{"daily_morning", "每日早间"},
		{"every_4h", "每 4 小时"},
		{"manual", "仅手动"},
	}
	ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
		ui.Text("巡检频率：").Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
		for _, pr := range presets {
			pr := pr
			s.renderProjectTabPill(keyPrefix+"-"+pr.id, pr.label, 0, false, current == pr.id, func() {
				onPick(pr.id)
			})
		}
	})
}

func (s *Shell) renderAddLoopModal(svc *loop.Service, st *loopsShellState, snap *loopsViewSnapshot, nav loopsNav) {
	allProjects := snap.projects
	nonVaultCount := len(snap.nonVaultProjects)
	closeFn := func() {
		st.addModalOpen = false
		s.touchLoopsUI()
	}
	selectedProjectIDs := func() []string {
		if st.addScopeAll {
			return nil
		}
		var pids []string
		for _, p := range allProjects {
			if st.addSelectedProjs[p.ID] {
				pids = append(pids, p.ID)
			}
		}
		return pids
	}

	effectiveSemanticMode := func() string {
		if st.addSemanticChoice == loop.SemanticModeOn || st.addSemanticChoice == loop.SemanticModeOff {
			return st.addSemanticChoice
		}
		return loop.DefaultSemanticMode(selectedProjectIDs(), allProjects)
	}

	modalSub := "设定长期巡检目标，本机自动跨所选项目测算确定性指标并生成 A/B 改进方案。"
	packMaxH := float32(132)
	if nav.sc.compact {
		modalSub = ""
		packMaxH = 96
	}

	s.consoleModalDialog("loops-add-modal", "新建业务巡检 Loop", modalSub, 560, closeFn, func() {
		// 1. Scope selector
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			ui.Text("巡检范围：").Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
			s.renderProjectTabPill("add-scope-all", fmt.Sprintf("全部可访问项目 (%d)", nonVaultCount), 0, false, st.addScopeAll, func() {
				st.addScopeAll = true
				st.addConfirmScopeGate = false
				// Reset narrow-scope AI consent when widening to open-ended "all projects"
				if st.addSemanticChoice == loop.SemanticModeOn {
					st.addSemanticChoice = ""
				}
				s.bumpLoopsRevOnUI()
			})
			s.renderProjectTabPill("add-scope-pick", "指定项目组合", 0, false, !st.addScopeAll, func() {
				st.addScopeAll = false
				st.addConfirmScopeGate = false
				s.bumpLoopsRevOnUI()
			})
		})
		if !st.addScopeAll && len(allProjects) > 0 {
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, p := range allProjects {
					p := p
					on := st.addSelectedProjs[p.ID]
					lbl := p.Title
					if p.Isolated {
						lbl = "🔒 " + lbl
					}
					if on {
						lbl = "✓ " + lbl
					}
					s.renderProjectTabPill("pick-p-"+p.ID, lbl, 0, false, on, func() {
						st.addSelectedProjs[p.ID] = !on
						st.addConfirmScopeGate = false
						// Adding an isolated vault project resets implicit/prior AI egress consent back to default off
						if !on && p.Isolated && st.addSemanticChoice == loop.SemanticModeOn {
							st.addSemanticChoice = ""
						}
						s.bumpLoopsRevOnUI()
					})
				}
			})
		}

		// 2. Schedule frequency selector
		s.renderSchedulePresetSelector("add-sched", st.addSchedulePreset, func(picked string) {
			st.addSchedulePreset = picked
			s.bumpLoopsRevOnUI()
		})

		renderSemanticRow := func(keyPrefix string) {
			semOn := effectiveSemanticMode() == loop.SemanticModeOn
			ui.Column().Style(style.Width(style.Fill), style.Gap(4)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
					ui.Text("语义模式：").Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
					s.renderProjectTabPill(keyPrefix+"-sem-on", "✨ 按需 AI 语义审查（仅变更文件调用 Flash）", 0, false, semOn, func() {
						st.addSemanticChoice = loop.SemanticModeOn
						st.addConfirmScopeGate = false
						s.touchLoopsUI()
					})
					s.renderProjectTabPill(keyPrefix+"-sem-off", "仅确定性规则（0 Token）", 0, false, !semOn, func() {
						st.addSemanticChoice = loop.SemanticModeOff
						st.addConfirmScopeGate = false
						s.touchLoopsUI()
					})
				})
				semHint := "默认跨全部项目仅运行本地确定性规则（0 Token）；指定具体非金库项目后自动开启 AI 语义审查，也可手动切换。"
				if semOn {
					semHint = "将对所选项目文档脱敏密钥后调用 Flash 模型（每轮最多 6 份，未改文档命中本地缓存 0 Token）。"
				}
				ui.Text(semHint).Style(style.FontSize(11), style.TextColor(theme.Ink3))
			})
		}

		if !st.addManualMode {
			commitPromptLoop := func(modeOverride string) {
				prompt := strings.TrimSpace(s.strSig("loops:add:prompt", &st.addPromptDraft).Peek())
				if prompt == "" {
					s.loopsToast("请输入一句话巡检目标描述")
					return
				}
				if !st.addScopeAll && len(selectedProjectIDs()) == 0 {
					s.loopsToast("请至少勾选一个巡检项目")
					return
				}
				draft, mdefs := loop.SynthesizeCustomLoopFromPrompt(prompt)
				draft.ProjectIDs = selectedProjectIDs()
				if st.addSchedulePreset != "" {
					draft.SchedulePreset = st.addSchedulePreset
				}
				if modeOverride != "" {
					draft.SemanticMode = modeOverride
				} else {
					draft.SemanticMode = effectiveSemanticMode()
				}
				var specs []loop.MetricSpec
				for _, d := range mdefs {
					specs = append(specs, loop.MetricSpec{Def: d})
				}
				created, err := svc.Store().CreateLoop(draft, specs)
				if err != nil {
					s.loopsToast(err.Error())
					return
				}
				st.addPromptDraft = ""
				st.addConfirmScopeGate = false
				s.setStr("loops:add:prompt", &st.addPromptDraft, "")
				st.addModalOpen = false
				nav.navigate(created.ID, "")
				s.runLoopFromUI(svc, created.ID, func(rec loop.RunRecord, rerr error) {
					if rerr != nil {
						s.loopsToast(rerr.Error())
					} else {
						s.loopsToast(rec.Summary)
					}
				})
			}

			generateNow := func() {
				prompt := strings.TrimSpace(s.strSig("loops:add:prompt", &st.addPromptDraft).Peek())
				if prompt == "" {
					s.loopsToast("请输入一句话巡检目标描述")
					return
				}
				if !st.addScopeAll && len(selectedProjectIDs()) == 0 {
					s.loopsToast("请至少勾选一个巡检项目")
					return
				}
				if st.addScopeAll && nonVaultCount > 1 && st.addSemanticChoice == "" {
					st.addConfirmScopeGate = true
					s.touchLoopsUI()
					return
				}
				commitPromptLoop("")
			}

			modalFieldLabel("一句话巡检目标（自动匹配行业指标、抽取器与 RUBRIC 规则）")
			s.bindArea("loops:add:prompt", &st.addPromptDraft, nil).Lines(2, 4).
				Placeholder("例如：检查所选项目合同有没有漏写违约赔偿上限，并预警 30 天内到期续签协议…").
				Key("loops-add-prompt-in").Style(modalAreaStyle())

			renderSemanticRow("add")

			if st.addConfirmScopeGate && st.addScopeAll && nonVaultCount > 1 && st.addSemanticChoice == "" {
				iris := theme.Seed(theme.SeedIris)
				ui.Column().Key("add-scope-gate-bar").Style(
					style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(8),
					style.Background(iris.Container.Alpha(0.55)),
					style.BorderWidth(1), style.BorderColor(iris.Primary.Alpha(0.45)),
				).Children(func() {
					ui.Text("一句话自由目标通常需要开启 AI 读取所选文件内容才能精准核查：").Style(
						style.FontSize(12), style.FontWeight(600), style.TextColor(iris.OnContainer),
					)
					ui.Row().Style(style.Gap(8), style.Wrap(true), style.Align(style.Center)).Children(func() {
						s.loopsPrimaryBtn("gate-pick-proj", "选择项目并启用 AI（推荐）", func() {
							st.addScopeAll = false
							st.addConfirmScopeGate = false
							s.bumpLoopsRevOnUI()
						})
						s.consoleQuietBtn("gate-all-local", "全部项目，仅本地规则", func() {
							st.addSemanticChoice = loop.SemanticModeOff
							st.addConfirmScopeGate = false
							commitPromptLoop(loop.SemanticModeOff)
						})
						s.consoleQuietBtn("gate-all-ai", "全部项目并启用 AI", func() {
							st.addSemanticChoice = loop.SemanticModeOn
							st.addConfirmScopeGate = false
							commitPromptLoop(loop.SemanticModeOn)
						})
					})
				})
			}

			modalFieldLabel("或直接选用预置泛业务巡检包（仅本地规则 · 0 Token）")
			ui.ScrollView().Key("modal-pk-sv").Style(style.Width(style.Fill), style.MaxHeight(packMaxH)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
					for _, pk := range s.AvailableLoopPacks() {
						pk := pk
						if len(pk.Spec.Templates) == 0 {
							continue
						}
						tpl := pk.Spec.Templates[0]
						ui.Row().Key("modal-pk-"+pk.ID).Style(
							style.Width(style.Fill), style.Padding(6, 10), style.Radius(10), style.Gap(8),
							style.Align(style.Center), style.Background(theme.Surface),
						).Children(func() {
							ui.Text(tpl.Icon + " " + tpl.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
							s.consoleQuietBtn("modal-pk-use-"+pk.ID, "添加", func() {
								if !st.addScopeAll && len(selectedProjectIDs()) == 0 {
									s.loopsToast("请至少勾选一个巡检项目")
									return
								}
								st.addPromptDraft = ""
								s.setStr("loops:add:prompt", &st.addPromptDraft, "")
								st.addModalOpen = false
								tplCopy := tpl
								if st.addSchedulePreset != "" {
									tplCopy.DefaultSchedule = st.addSchedulePreset
								}
								s.instantiatePackTemplate(svc, pk, tplCopy, selectedProjectIDs())
							})
						})
					}
				})
			})

			modalFooter(func() {
				s.consoleQuietBtn("add-loop-manual", "手动填写字段", func() {
					// Preserve synthesized pack Domain, Icon, Rubric, MustReport, and Metrics when switching to manual mode (L-32)!
					prompt := strings.TrimSpace(s.strSig("loops:add:prompt", &st.addPromptDraft).Peek())
					if prompt != "" {
						draft, mdefs := loop.SynthesizeCustomLoopFromPrompt(prompt)
						st.addTitleDraft = draft.Title
						st.addIconDraft = draft.Icon
						st.addDomainDraft = draft.Domain
						st.addPackIDDraft = draft.PackID
						st.addTemplateIDDraft = draft.TemplateID
						st.addPackVerDraft = draft.PackVersion
						st.addRubricDraft = draft.RubricMD
						st.addMustReportDraft = draft.MustReport
						st.addMetricsDraft = mdefs
						st.addObjectiveDraft = draft.Objective
						s.setStr("loops:add:title", &st.addTitleDraft, draft.Title)
						s.setStr("loops:add:obj", &st.addObjectiveDraft, draft.Objective)
					}
					st.addManualMode = true
					s.bumpLoopsRevOnUI()
				})
				s.consoleQuietBtn("add-loop-cancel", "取消", closeFn)
				s.loopsPrimaryBtn("add-loop-gen", "自动生成并体检", generateNow)
			})
		} else {
			saveManual := func() {
				title := strings.TrimSpace(s.strSig("loops:add:title", &st.addTitleDraft).Peek())
				obj := strings.TrimSpace(s.strSig("loops:add:obj", &st.addObjectiveDraft).Peek())
				if title == "" || obj == "" {
					s.loopsToast("请填写标题与巡检目标")
					return
				}
				if !st.addScopeAll && len(selectedProjectIDs()) == 0 {
					s.loopsToast("请至少勾选一个巡检项目")
					return
				}
				synth, mdefs := loop.SynthesizeCustomLoopFromPrompt(title + " " + obj)
				if len(st.addMetricsDraft) > 0 {
					mdefs = st.addMetricsDraft
				}
				var specs []loop.MetricSpec
				for _, d := range mdefs {
					specs = append(specs, loop.MetricSpec{Def: d})
				}
				domain := firstNonEmptyLoopStr(st.addDomainDraft, synth.Domain)
				rubric := firstNonEmptyLoopStr(st.addRubricDraft, synth.RubricMD)
				mustRep := st.addMustReportDraft
				if len(mustRep) == 0 {
					mustRep = synth.MustReport
				}
				created, err := svc.Store().CreateLoop(loop.Loop{
					PackID:         firstNonEmptyLoopStr(st.addPackIDDraft, synth.PackID),
					TemplateID:     firstNonEmptyLoopStr(st.addTemplateIDDraft, synth.TemplateID),
					PackVersion:    firstNonEmptyLoopStr(st.addPackVerDraft, synth.PackVersion),
					Title:          title,
					Icon:           firstNonEmptyLoopStr(st.addIconDraft, synth.Icon),
					Domain:         domain,
					Objective:      obj,
					RubricMD:       rubric,
					MustReport:     mustRep,
					SemanticMode:   effectiveSemanticMode(),
					ProjectIDs:     selectedProjectIDs(),
					SchedulePreset: st.addSchedulePreset,
				}, specs)
				if err != nil {
					s.loopsToast(err.Error())
					return
				}
				st.addPromptDraft = ""
				s.setStr("loops:add:prompt", &st.addPromptDraft, "")
				st.addModalOpen = false
				nav.navigate(created.ID, "")
				s.runLoopFromUI(svc, created.ID, func(rec loop.RunRecord, rerr error) {
					if rerr == nil {
						s.loopsToast(rec.Summary)
					}
				})
			}

			modalFieldLabel("巡检标题")
			s.bindInput("loops:add:title", &st.addTitleDraft, nil).Placeholder("输入简明巡检标题").Key("l-man-title").Style(style.Width(style.Fill), s.consoleInputStyle())
			modalFieldLabel("巡检目标与核查口径")
			s.bindArea("loops:add:obj", &st.addObjectiveDraft, nil).Lines(3, 6).Placeholder("输入详细巡检目标、核查范围与风险关注点").Key("l-man-obj").Style(modalAreaStyle())

			renderSemanticRow("l-man")

			modalFooter(func() {
				s.consoleQuietBtn("l-man-back", "← 返回一句话生成", func() {
					st.addManualMode = false
					s.bumpLoopsRevOnUI()
				})
				s.consoleQuietBtn("l-man-cancel", "取消", closeFn)
				s.loopsPrimaryBtn("l-man-create", "创建并体检", saveManual)
			})
		}
	})
}

func (s *Shell) renderEditSolutionModal(svc *loop.Service, st *loopsShellState) {
	closeFn := func() {
		st.editingSolID = ""
		st.editingSolSurface = ""
		s.touchLoopsUI()
	}
	s.consoleModalDialog("loops-edit-sol", "编辑方案规格与修订草稿", "修改后会递增方案版本号，并自动重新生成待审变更 Diff 与行动包。", 560, closeFn, func() {
		modalFieldLabel("方案标题")
		s.bindInput("loops:es:title", &st.editSolTitleDraft, nil).Placeholder("方案标题").Key("es-title").Style(style.Width(style.Fill), s.consoleInputStyle())
		modalFieldLabel("方案摘要")
		s.bindInput("loops:es:sum", &st.editSolSummaryDraft, nil).Placeholder("一句话方案摘要").Key("es-sum").Style(style.Width(style.Fill), s.consoleInputStyle())
		modalFieldLabel("执行步骤与说明（支持 Markdown）")
		s.bindArea("loops:es:spec", &st.editSolSpecDraft, nil).Lines(3, 5).Placeholder("执行步骤说明").Key("es-spec").Style(modalAreaStyle())
		if st.editSolFileDraft != "" {
			modalFieldLabel("目标文档建议全文")
			s.bindArea("loops:es:file", &st.editSolFileDraft, nil).Lines(3, 6).Placeholder("目标文档建议全文").Key("es-file").Style(modalAreaStyle())
		}
		modalFooter(func() {
			s.consoleQuietBtn("es-cancel", "取消", closeFn)
			s.loopsPrimaryBtn("es-save", "保存方案修改", func() {
				t := s.strSig("loops:es:title", &st.editSolTitleDraft).Peek()
				sum := s.strSig("loops:es:sum", &st.editSolSummaryDraft).Peek()
				sp := s.strSig("loops:es:spec", &st.editSolSpecDraft).Peek()
				fl := st.editSolFileDraft
				if fl != "" {
					fl = s.strSig("loops:es:file", &st.editSolFileDraft).Peek()
				}
				sol, err := svc.Store().ReviseSolution(st.editingSolID, t, sum, sp, fl, "", "human")
				if err == nil && sol.LatestChangeSet != nil {
					if cs, serr := svc.StartSolution(sol.ID); serr == nil {
						s.StageChangeSetCandidates(cs)
					}
				}
				st.editingSolID = ""
				st.editingSolSurface = ""
				s.bumpLoopsRevOnUI()
				s.loopsToast("已保存方案修改")
			})
		})
	})
}

func (s *Shell) renderAddMetricModal(svc *loop.Service, st *loopsShellState, loopID string) {
	closeFn := func() {
		st.metricModal = false
		st.metricModalSurface = ""
		s.touchLoopsUI()
	}
	s.consoleModalDialog("loops-add-metric", "新增确定性业务指标", "所有指标均通过本机类型化查询确定性测算，禁止大模型主观打分。", 500, closeFn, func() {
		modalFieldLabel("指标统计类型")
		ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
			kindPill := func(src, op, lbl string) {
				on := st.mSourceKind == src && st.mOp == op
				s.renderProjectTabPill("am-k-"+src+"-"+op, lbl, 0, false, on, func() {
					st.mSourceKind = src
					st.mOp = op
					s.bumpLoopsRevOnUI()
				})
			}
			kindPill("table_rows", "count", "台账条件计数")
			kindPill("table_rows", "sum", "台账金额求和")
			kindPill("project_files", "conflict_pairs", "跨文档口径冲突组数")
			kindPill("project_files", "stale_files", "超 30 天未更新文档数")
		})

		modalFieldLabel("指标名称")
		s.bindInput("loops:am:name", &st.mNameDraft, nil).Placeholder("例如：无负责人高优政企商机数").Key("am-name").Style(style.Width(style.Fill), s.consoleInputStyle())
		modalFieldLabel("计量单位")
		s.bindInput("loops:am:unit", &st.mUnitDraft, nil).Placeholder("例如：个 / 单 / 元 / 份").Key("am-unit").Style(style.Width(style.Fill), s.consoleInputStyle())

		if st.mSourceKind == "table_rows" {
			modalFieldLabel("目标表格列名（如 owner / status / amount）")
			s.bindInput("loops:am:field", &st.mFieldDraft, nil).Placeholder("例如：owner 或 status").Key("am-field").Style(style.Width(style.Fill), s.consoleInputStyle())
			modalFieldLabel("筛选匹配值（留空则统计该列非空记录；输入 empty 统计缺失项）")
			s.bindInput("loops:am:val", &st.mValDraft, nil).Placeholder("例如：待处理 或 empty").Key("am-val").Style(style.Width(style.Fill), s.consoleInputStyle())
		}

		modalFooter(func() {
			s.consoleQuietBtn("am-cancel", "取消", closeFn)
			s.loopsPrimaryBtn("am-save", "冻结并测算指标", func() {
				name := strings.TrimSpace(s.strSig("loops:am:name", &st.mNameDraft).Peek())
				unit := strings.TrimSpace(s.strSig("loops:am:unit", &st.mUnitDraft).Peek())
				fld := strings.TrimSpace(s.strSig("loops:am:field", &st.mFieldDraft).Peek())
				val := strings.TrimSpace(s.strSig("loops:am:val", &st.mValDraft).Peek())
				if name == "" {
					s.loopsToast("请输入指标名称")
					return
				}
				def := modules.LoopMetricDefSpec{
					Name:       name,
					Unit:       unit,
					SourceKind: st.mSourceKind,
					Op:         st.mOp,
					Direction:  "down",
				}
				if def.SourceKind == "" {
					def.SourceKind = "project_files"
					def.Op = "conflict_pairs"
				}
				if def.SourceKind == "table_rows" {
					if def.Op == "sum" {
						def.Field = firstNonEmptyLoopStr(fld, "amount")
					}
					if fld != "" {
						switch {
						case strings.EqualFold(val, "empty") || val == "空":
							def.Filters = []modules.LoopMetricFilter{{Field: fld, Op: "empty"}}
						case val != "":
							def.Filters = []modules.LoopMetricFilter{{Field: fld, Op: "contains", Value: val}}
						default:
							def.Filters = []modules.LoopMetricFilter{{Field: fld, Op: "not_empty"}}
						}
					}
				}
				_, _ = svc.Store().UpsertMetricSpec(loopID, loop.MetricSpec{Def: def})
				st.metricModal = false
				st.metricModalSurface = ""
				s.runLoopFromUI(svc, loopID, func(loop.RunRecord, error) {
					s.loopsToast("已冻结新指标并完成基线测算")
				})
			})
		})
	})
}

// ==================== LOCALIZATION & DISPLAY FORMATTERS ====================

func formatSchedulePresetLabel(preset string) string {
	switch preset {
	case "workday_morning":
		return "工作日早间"
	case "daily_morning":
		return "每日早间"
	case "every_4h":
		return "每 4 小时"
	case "manual":
		return "仅手动"
	default:
		return "工作日早间"
	}
}

func nextSchedulePreset(cur string) string {
	order := []string{"workday_morning", "daily_morning", "every_4h", "manual"}
	for i, p := range order {
		if p == cur {
			return order[(i+1)%len(order)]
		}
	}
	return "workday_morning"
}

func formatCategoryLabel(cat string) string {
	if cat == loop.CategoryBigIdea {
		return "全局改进"
	}
	return "细节毛刺"
}

func formatScopeLabel(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "small":
		return "小改"
	case "medium":
		return "中等"
	case "large":
		return "较大"
	default:
		return scope
	}
}

func formatRiskLabel(risk string) string {
	switch strings.ToLower(strings.TrimSpace(risk)) {
	case "low":
		return "低"
	case "medium":
		return "中"
	case "high":
		return "高"
	default:
		return risk
	}
}

func formatChangeSetStatusLabel(status string) string {
	switch status {
	case loop.ChangeSetDrafting:
		return "草稿准备中"
	case loop.ChangeSetInReview:
		return "状态：待确认"
	case loop.ChangeSetProposed:
		return "状态：已提交提案"
	case loop.ChangeSetApplied:
		return "状态：已采纳落盘"
	case loop.ChangeSetPartiallyApplied:
		return "状态：部分提案已合入"
	case loop.ChangeSetRejected:
		return "状态：提案已被驳回"
	case loop.ChangeSetWithdrawn:
		return "状态：提案已撤回"
	case loop.ChangeSetHandedOff:
		return "状态：已转交执行"
	case loop.ChangeSetStale:
		return "状态：存在并发冲突"
	default:
		return "状态：" + status
	}
}

func formatRunStatusBadge(status string) (string, style.Color, style.Color) {
	switch status {
	case "gate_closed":
		return "0-Token 休眠", theme.SurfaceContainer, theme.Ink2
	case "completed":
		p := theme.Seed(theme.SeedMoss)
		return "已完成", p.Container, p.OnContainer
	case "error":
		return "执行异常", theme.ErrBg, theme.ErrFg
	default:
		return status, theme.SurfaceContainer, theme.Ink2
	}
}

func friendlyDocPath(p string) string {
	switch {
	case strings.Contains(p, "/project/doc.json"):
		clean := strings.Replace(p, "/project/doc.json", ".docx", 1)
		return clean
	case strings.Contains(p, "/sheet/sheet.json"):
		clean := strings.Replace(p, "/sheet/sheet.json", ".xlsx", 1)
		return clean
	case strings.Contains(p, "/project/deck.json"):
		clean := strings.Replace(p, "/project/deck.json", ".pptx", 1)
		return clean
	default:
		_ = filepath.Base
		return p
	}
}

func loopHealthStyle(health string) (string, style.Color, style.Color) {
	switch health {
	case loop.HealthAtRisk:
		return "高风险", theme.ErrBg, theme.ErrFg
	case loop.HealthAttention:
		return "需关注", theme.WaitBg, theme.WaitFg
	default:
		p := theme.Seed(theme.SeedMoss)
		return "运行健康", p.Container, p.OnContainer
	}
}

func priorityBadgeColors(priority string) (style.Color, style.Color) {
	switch priority {
	case loop.PriorityCritical:
		return theme.ErrBg, theme.ErrFg
	case loop.PriorityHigh:
		return theme.WaitBg, theme.WaitFg
	case loop.PriorityMedium:
		p := theme.Seed(theme.SeedIris)
		return p.Container, p.OnContainer
	default:
		return theme.SurfaceContainer, theme.Ink2
	}
}

func firstRunesLoop(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}
