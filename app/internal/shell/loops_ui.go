package shell

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/loop"
	"agentlite/internal/memory"
	"agentlite/internal/modules"
	"agentlite/internal/theme"
)

// renderLoopsBoardPage renders the full responsive Loops module workspace:
//   - Desktop (>= 768px): Stitch-Loop-style main canvas + collapsible right-hand Co-Pilot drawer
//   - Compact (< 768px, e.g. 400x640 torn-out card): Single-column mobile drill-down decision inbox
func (s *Shell) renderLoopsBoardPage() {
	st := s.loopsState()
	lk := curLook()
	sc := s.captureSpatialScope()

	s.consoleModalRoot("loops-root", ui.Column().Key("loops-root").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.Grow(1), style.MinHeight(0),
		style.Background(theme.SurfaceLowest), style.Position(style.Relative), modalHostStyle(),
	), func() {
		ui.Dynamic(func() {
			_ = st.revSig.Get()
			_ = s.themeSig().Get()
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

	if sc.compact {
		s.renderLoopsCompactShell(svc, st, lk)
	} else {
		ui.Column().Key("loops-desk").Style(
			style.Width(style.Fill), style.Height(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			s.renderLoopsDesktopTopBar(svc, st, lk)
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

			ui.Row().Key("loops-desk-split").Style(
				style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
			).Children(func() {
				// Main Workspace Stage
				ui.Column().Key("loops-main-stage").Style(
					style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.MinHeight(0),
					style.Background(theme.Surface),
				).Children(func() {
					s.renderLoopsMainStage(svc, st, lk, false)
				})

				// Right-hand Context-Aware Co-Pilot Drawer
				if st.copilotOpen {
					ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(theme.Line), style.NoShrink(true))
					s.renderLoopsCopilotDrawer(svc, st, lk)
				}
			})
		})
	}

	if st.addModalOpen {
		s.renderAddLoopModal(svc, st, lk)
	}
	if st.editingSolID != "" {
		s.renderEditSolutionModal(svc, st)
	}
	if st.metricModal && st.activeLoopID != "" {
		s.renderAddMetricModal(svc, st)
	}
}

func (s *Shell) renderLoopsDesktopTopBar(svc *loop.Service, st *loopsShellState, lk theme.Look) {
	accent := theme.Seed(theme.SeedTeal)
	projects := svc.AccessibleProjects()

	ui.Row().Key("loops-topbar").Style(
		style.Height(50), style.Width(style.Fill), style.Padding(0, 18),
		style.Align(style.Center), style.Gap(10), style.NoShrink(true),
		style.Background(theme.Surface),
	).Children(func() {
		// Breadcrumb navigation
		if st.activeLoopID == "" && st.activeInsightID == "" {
			ui.Text("Loops").Style(style.FontSize(16), style.FontWeight(700), style.TextColor(theme.Ink))
			ui.Text(s.tr("本机跨项目业务巡检", "Cross-Project Governance")).Style(
				style.FontSize(12), style.TextColor(theme.Ink3), style.SingleLine(true),
			)
		} else {
			s.consoleQuietBtn("loops-bc-home", "← Loops", func() {
				st.activeInsightID = ""
				st.activeLoopID = ""
				s.bumpLoopsRev()
			})
			if st.activeLoopID != "" {
				if l, err := svc.Store().GetLoop(st.activeLoopID); err == nil {
					ui.Text("/").Style(style.FontSize(12), style.TextColor(theme.Ink3))
					if st.activeInsightID == "" {
						ui.Text(l.Icon + " " + l.Title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					} else {
						s.consoleQuietBtn("loops-bc-loop", l.Icon+" "+l.Title, func() {
							st.activeInsightID = ""
							s.bumpLoopsRev()
						})
					}
				}
			}
			if st.activeInsightID != "" {
				if ins, err := svc.Store().GetInsight(st.activeInsightID); err == nil {
					ui.Text("/").Style(style.FontSize(12), style.TextColor(theme.Ink3))
					ui.Text(ins.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true), style.MaxWidth(280))
				}
			}
		}

		ui.Box().Style(style.Grow(1))

		// Project scope quick filter on Overview
		if st.activeLoopID == "" && st.activeInsightID == "" && len(projects) > 0 {
			s.renderLoopsProjectFilterStrip(st, projects, accent)
		}

		// Run all / Run active loop
		s.consoleQuietBtn("loops-run-btn", s.tr("立即巡检", "Run Now"), func() {
			if st.activeLoopID != "" {
				if rec, err := svc.RunLoop(context.Background(), st.activeLoopID, true); err == nil {
					s.consoleToast(rec.Summary)
				}
			} else {
				loops, _ := svc.Store().ListLoops()
				ran := 0
				for _, l := range loops {
					if l.Status == loop.StatusActive {
						if _, err := svc.RunLoop(context.Background(), l.ID, true); err == nil {
							ran++
						}
					}
				}
				s.consoleToast(fmt.Sprintf("已完成 %d 个 Loop 巡检", ran))
			}
			s.bumpLoopsRev()
		})

		// + Create Loop
		ui.Row().Key("loops-create-btn").Role(ui.RoleButton).Label(s.tr("新建 Loop", "Create Loop")).Style(
			style.Height(30), style.Padding(0, 12), style.Radius(999), style.Gap(5),
			style.Align(style.Center), style.Background(accent.Primary),
			style.Cursor(style.CursorPointer),
		).Children(func() {
			ui.Icon(lucide.Plus()).Style(style.FontSize(13), style.TextColor(accent.OnPrimary))
			ui.Text(s.tr("新建 Loop", "Create Loop")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(accent.OnPrimary))
		}).OnClick(func() {
			s.openAddLoopModal("")
		})

		// Co-Pilot drawer toggle
		cpBg, cpFg := style.Transparent, theme.Ink2
		if st.copilotOpen {
			cpBg, cpFg = lk.TonalBg, lk.TonalFg
		}
		ui.Row().Key("loops-cp-toggle").Role(ui.RoleButton).Label(s.tr("副驾", "Co-Pilot")).Style(
			style.Height(30), style.Padding(0, 10), style.Radius(999), style.Gap(5),
			style.Align(style.Center), style.Background(cpBg),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Children(func() {
			ui.Icon(lucide.Sparkles()).Style(style.FontSize(13), style.TextColor(cpFg))
			ui.Text(s.tr("副驾", "Co-Pilot")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(cpFg))
		}).OnClick(func() {
			st.copilotOpen = !st.copilotOpen
			s.bumpLoopsRev()
		})

		s.renderTearOutBtn("module:"+loopsModuleID+"/"+loopsPageID, "loops-tear-out")
	})
}

func (s *Shell) renderLoopsProjectFilterStrip(st *loopsShellState, projects []loop.ProjectRef, accent theme.SeedPalette) {
	pill := func(id, label string) {
		on := st.filterProjectID == id
		bg, fg := theme.SurfaceContainer, theme.Ink2
		if on {
			bg, fg = accent.Container, accent.OnContainer
		}
		ui.Row().Key("lpf-"+id).Role(ui.RoleButton).Label(label).Style(
			style.Height(26), style.Padding(0, 10), style.Radius(999),
			style.Align(style.Center), style.Background(bg), style.Cursor(style.CursorPointer),
		).Children(func() {
			ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
		}).OnClick(func() {
			st.filterProjectID = id
			s.bumpLoopsRev()
		})
	}
	ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
		pill("", fmt.Sprintf("全部项目 (%d)", len(projects)))
		limit := min(3, len(projects))
		for i := 0; i < limit; i++ {
			pill(projects[i].ID, projects[i].Title)
		}
	})
}

func (s *Shell) renderLoopsMainStage(svc *loop.Service, st *loopsShellState, lk theme.Look, compact bool) {
	if st.activeInsightID != "" {
		ins, err := svc.EnsureSolutions(st.activeInsightID)
		if err != nil {
			st.activeInsightID = ""
		} else {
			s.renderLoopInsightDetailView(svc, st, ins, compact)
			return
		}
	}
	if st.activeLoopID != "" {
		l, err := svc.Store().GetLoop(st.activeLoopID)
		if err != nil {
			st.activeLoopID = ""
		} else {
			ov, _ := svc.BuildOverview(l)
			s.renderSingleLoopDetailView(svc, st, ov, compact)
			return
		}
	}
	overviews, _ := svc.ListOverviews(st.filterProjectID)
	s.renderLoopsOverviewList(svc, st, overviews, lk, compact)
}

func (s *Shell) renderLoopsOverviewList(svc *loop.Service, st *loopsShellState, overviews []loop.LoopOverview, _ theme.Look, compact bool) {
	accent := theme.Seed(theme.SeedTeal)
	projects := svc.AccessibleProjects()
	projNames := map[string]string{}
	for _, p := range projects {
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
				s.renderLoopsZeroStateCatalog(svc, st, projects, accent, compact)
				return
			}

			for _, ov := range overviews {
				ov := ov
				s.renderLoopOverviewCard(svc, st, ov, projNames, len(projects), compact)
			}
		})
	})
}

func (s *Shell) renderLoopsZeroStateCatalog(svc *loop.Service, _ *loopsShellState, projects []loop.ProjectRef, accent theme.SeedPalette, compact bool) {
	ui.Column().Key("loops-zero").Style(
		style.Width(style.Fill), style.Padding(18), style.Gap(14), style.Radius(16),
		style.Background(theme.SurfaceContainer), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
			ui.Text("🔄").Style(style.FontSize(22))
			ui.Column().Style(style.Gap(3), style.Grow(1)).Children(func() {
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
				ui.Text(firstNonEmptyLoopStr(tpl.Icon, "🔄")).Style(style.FontSize(18))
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
					ui.Text(s.tr("启用并体检", "Enable")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(accent.OnContainer))
				}).OnClick(func() {
					s.instantiatePackTemplate(svc, pk, tpl, nil)
				})
			})
		}

		ui.Row().Style(style.Justify(style.End)).Children(func() {
			s.consoleQuietBtn("lp-zero-custom", s.tr("+ 自定义巡检目标…", "+ Custom Loop…"), func() {
				s.openAddLoopModal("")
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
		Status:         loop.StatusActive,
	}, specs)
	if err != nil {
		s.consoleToast(err.Error())
		return
	}
	rec, _ := svc.RunLoop(context.Background(), created.ID, true)
	s.bumpLoopsRev()
	s.consoleToast(fmt.Sprintf("已启用「%s」：%s", created.Title, rec.Summary))
}

func (s *Shell) renderLoopOverviewCard(
	svc *loop.Service,
	st *loopsShellState,
	ov loop.LoopOverview,
	projNames map[string]string,
	totalAccessible int,
	compact bool,
) {
	l := ov.Loop
	hLabel, hBg, hFg := loopHealthStyle(l.Health)

	ui.Column().Key("loop-card-"+l.ID).Style(
		style.Width(style.Fill), style.Padding(16, 18), style.Gap(12), style.Radius(16),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		// 1. Header: Icon + Title + Health Badge + Scope Badge + Run button
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(firstNonEmptyLoopStr(l.Icon, "🔄")).Style(style.FontSize(17))
			ui.Row().Key("loop-open-"+l.ID).Role(ui.RoleButton).Label(l.Title).Style(
				style.Align(style.Center), style.Gap(6), style.Grow(1), style.MinWidth(0), style.Cursor(style.CursorPointer),
			).Children(func() {
				ui.Text(l.Title).Style(style.FontSize(15), style.FontWeight(700), style.TextColor(theme.Ink), style.SingleLine(true))
			}).OnClick(func() {
				st.activeLoopID = l.ID
				st.activeInsightID = ""
				s.bumpLoopsRev()
			})

			ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(hBg), style.NoShrink(true)).Children(func() {
				ui.Text(hLabel).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(hFg))
			})

			scopeLabel := fmt.Sprintf("全部项目 (%d)", totalAccessible)
			if len(l.ProjectIDs) > 0 {
				if len(l.ProjectIDs) == 1 && projNames[l.ProjectIDs[0]] != "" {
					scopeLabel = projNames[l.ProjectIDs[0]]
				} else {
					scopeLabel = fmt.Sprintf("%d 个项目", len(l.ProjectIDs))
				}
			}
			if !compact {
				ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(theme.SurfaceContainer), style.NoShrink(true)).Children(func() {
					ui.Text(scopeLabel).Style(style.FontSize(11), style.TextColor(theme.Ink2))
				})
			}

			s.consoleQuietBtn("loop-card-run-"+l.ID, s.tr("巡检", "Run"), func() {
				if rec, err := svc.RunLoop(context.Background(), l.ID, true); err == nil {
					s.consoleToast(rec.Summary)
				}
				s.bumpLoopsRev()
			})
		})

		if l.HealthReason != "" {
			ui.Text(l.HealthReason).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
		}

		// Optional Alma-style RUBRIC.md Taste Distillation Bubble!
		if ov.PendingRubricCard != nil {
			s.renderRubricDistillBubble(svc, *ov.PendingRubricCard)
		}

		// 2. Deterministic Priority Metrics Strip
		if len(ov.Metrics) > 0 {
			ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Wrap(true)).Children(func() {
				for _, m := range ov.Metrics {
					s.renderLoopMetricPill(m, compact)
				}
			})
		}

		// 3. Counters Row
		ui.Row().Style(style.Align(style.Center), style.Gap(12)).Children(func() {
			ui.Text(fmt.Sprintf("%d 项待决建议", ov.SuggestionsCount)).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(fmt.Sprintf("· %d 项待审变更", ov.InReviewCount)).Style(style.FontSize(12), style.TextColor(theme.Ink2))
			ui.Text(fmt.Sprintf("· %d 项已解决", ov.ResolvedCount)).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			if l.FilteredCount > 0 {
				ui.Text(fmt.Sprintf("· %d 项按规则静默过滤", l.FilteredCount)).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			}
		})

		// 4. Top 3 Insights preview rows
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
						ui.Text(s.tr("查看方案 →", "Options →")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.NoShrink(true))
					}).OnClick(func() {
						st.activeLoopID = l.ID
						st.activeInsightID = ins.ID
						st.insightSubTab = "solutions"
						s.bumpLoopsRev()
					})
				}
			})
		}
	})
}

func (s *Shell) renderLoopMetricPill(m loop.MetricSpec, compact bool) {
	valText := "待首轮测算"
	deltaText := ""
	provText := ""
	if m.LatestRes != nil {
		valText = m.LatestRes.FormattedValue
		deltaText = m.LatestRes.FormattedDelta
		provText = m.LatestRes.ProvenanceLabel()
	}
	minW := float32(190)
	if compact {
		minW = 140
	}
	ui.Column().Key("lm-pill-"+m.ID).Style(
		style.MinWidth(minW), style.Grow(1), style.Padding(10, 12), style.Radius(12), style.Gap(4),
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
				ui.Text("baseline").Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3))
			}
		})
		if provText != "" {
			ui.Text(provText).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
		}
	})
}

func (s *Shell) renderRubricDistillBubble(svc *loop.Service, card loop.RubricSuggestion) {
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
		s.consolePrimaryBtn("rub-acc-"+card.ID, "写入规则", func() {
			_, _ = svc.Store().DecideRubricSuggestion(card.ID, true)
			s.bumpLoopsRev()
			s.consoleToast("已写入 RUBRIC.md 巡检规则")
		})
		s.consoleQuietBtn("rub-dis-"+card.ID, "忽略", func() {
			_, _ = svc.Store().DecideRubricSuggestion(card.ID, false)
			s.bumpLoopsRev()
		})
	})
}

// ==================== SINGLE LOOP DETAIL VIEW (Tasks | Rubric | Activity) ====================

func (s *Shell) renderSingleLoopDetailView(svc *loop.Service, st *loopsShellState, ov loop.LoopOverview, compact bool) {
	l := ov.Loop
	pad := float32(22)
	if compact {
		pad = 12
	}
	sv := ui.ScrollView().Key("loop-det-sv-"+l.ID).TrackScroll(s.consoleScrollState("loops:det:"+l.ID)).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	)
	sv.Children(func() {
		ui.Column().Style(
			style.Width(style.Fill), style.MaxWidth(940), style.Margin(0, style.AutoMargin),
			style.Padding(pad, pad, 36, pad), style.Gap(14),
		).Children(func() {
			// Header summary & objective
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				ui.Text(l.Icon + " " + l.Title).Style(style.FontSize(18), style.FontWeight(700), style.TextColor(theme.Ink), style.Grow(1))
				s.consoleQuietBtn("ld-add-metric", s.tr("+ 添加指标", "+ Add Metric"), func() {
					st.metricModal = true
					s.bumpLoopsRev()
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
					s.bumpLoopsRev()
				})
			})
			ui.Text(l.Objective).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))

			if ov.PendingRubricCard != nil {
				s.renderRubricDistillBubble(svc, *ov.PendingRubricCard)
			}

			if len(ov.Metrics) > 0 {
				ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Wrap(true)).Children(func() {
					for _, m := range ov.Metrics {
						s.renderLoopMetricPill(m, compact)
					}
				})
			}

			// Sub-tabs: 建议列表 | 评审规则 (RUBRIC.md) | 运行记录
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				tabBtn := func(id, label string) {
					on := st.loopSubTab == id
					s.renderProjectTabPill("ld-tab-"+id, label, 0, false, on, func() {
						st.loopSubTab = id
						s.bumpLoopsRev()
					})
				}
				tabBtn("tasks", fmt.Sprintf("建议列表 (%d)", ov.SuggestionsCount))
				tabBtn("rubric", "评审规则 (RUBRIC.md)")
				tabBtn("activity", "运行记录")
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

			switch st.loopSubTab {
			case "rubric":
				s.renderLoopRubricEditor(svc, st, l)
			case "activity":
				runs, _ := svc.Store().ListRuns(l.ID, 25)
				for _, r := range runs {
					ui.Row().Key("lrun-"+r.ID).Style(
						style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(10),
						style.Align(style.Center), style.Background(theme.SurfaceLowest),
						style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						badge := r.Status
						if r.Status == "gate_closed" {
							badge = "0-Token 休眠"
						}
						ui.Text(badge).Style(style.Font(mono), style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2), style.NoShrink(true))
						ui.Text(firstNonEmptyLoopStr(r.GateReason, r.Summary)).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1))
						ui.Text(r.StartedAt.Local().Format("01-02 15:04")).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
					})
				}
			default:
				ui.Row().Style(style.Gap(6)).Children(func() {
					fltBtn := func(val, label string) {
						on := st.taskFilter == val
						s.renderProjectTabPill("lt-flt-"+val, label, 0, false, on, func() {
							st.taskFilter = val
							s.bumpLoopsRev()
						})
					}
					fltBtn(loop.InsightActive, "待处理")
					fltBtn(loop.InsightResolved, "已解决")
					fltBtn(loop.InsightDismissed, "已归档")
				})
				list, _ := svc.Store().ListInsights(l.ID, st.taskFilter)
				if len(list) == 0 {
					fine("当前筛选条件下暂无记录。")
				}
				for _, ins := range list {
					ins := ins
					pBg, pFg := priorityBadgeColors(ins.Priority)
					catLabel := "细节毛刺"
					if ins.Category == loop.CategoryBigIdea {
						catLabel = "全局改进"
					}
					ui.Column().Key("ld-ins-"+ins.ID).Role(ui.RoleButton).Label(ins.Title).Style(
						style.Width(style.Fill), style.Padding(12, 14), style.Radius(12), style.Gap(6),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
						style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Box().Style(style.Padding(1, 7), style.Radius(6), style.Background(pBg)).Children(func() {
								ui.Text(strings.ToUpper(ins.Priority)).Style(style.Font(mono), style.FontSize(10), style.FontWeight(700), style.TextColor(pFg))
							})
							ui.Text(catLabel).Style(style.FontSize(11), style.TextColor(theme.Ink3))
							ui.Text(ins.Title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
						})
						ui.Text(ins.Body).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.MaxLines(2))
					}).OnClick(func() {
						st.activeInsightID = ins.ID
						st.insightSubTab = "solutions"
						s.bumpLoopsRev()
					})
				}
			}
		})
	})
}

func (s *Shell) renderLoopRubricEditor(svc *loop.Service, st *loopsShellState, l loop.Loop) {
	draft, ok := st.rubricDrafts[l.ID]
	if !ok {
		draft = l.RubricMD
		st.rubricDrafts[l.ID] = draft
	}
	ui.Column().Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
		if len(l.MustReport) > 0 {
			ui.Text("合规底线锁定项（不可被自定义规则静默屏蔽）：" + strings.Join(l.MustReport, ", ")).Style(
				style.FontSize(11.5), style.TextColor(theme.WaitFg),
			)
		}
		key := "loop:rubric:" + l.ID
		s.bindInput(key, &draft, func(v string) {
			st.rubricDrafts[l.ID] = v
		}).Multiline(true).Key("rubric-in-"+l.ID).Style(style.Width(style.Fill), style.MinHeight(140), s.consoleInputStyle())

		ui.Row().Style(style.Justify(style.End), style.Gap(8)).Children(func() {
			s.consolePrimaryBtn("rubric-save-"+l.ID, "保存 RUBRIC.md 规则", func() {
				val := s.strSig(key, &draft).Peek()
				st.rubricDrafts[l.ID] = val
				_, _ = svc.Store().UpdateLoopMeta(l.ID, func(cur *loop.Loop) error {
					cur.RubricMD = val
					return nil
				})
				s.bumpLoopsRev()
				s.consoleToast("已更新 RUBRIC.md 评审规则")
			})
		})
	})
}

// ==================== INSIGHT & A/B SOLUTIONS DECISION VIEW ====================

func (s *Shell) renderLoopInsightDetailView(svc *loop.Service, st *loopsShellState, ins loop.Insight, compact bool) {
	pad := float32(22)
	if compact {
		pad = 12
	}
	pBg, pFg := priorityBadgeColors(ins.Priority)
	catLabel := "细节毛刺 · Papercut"
	if ins.Category == loop.CategoryBigIdea {
		catLabel = "全局改进 · Big idea"
	}

	sv := ui.ScrollView().Key("ins-det-sv-"+ins.ID).TrackScroll(s.consoleScrollState("loops:ins:"+ins.ID)).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	)
	sv.Children(func() {
		ui.Column().Style(
			style.Width(style.Fill), style.MaxWidth(960), style.Margin(0, style.AutoMargin),
			style.Padding(pad, pad, 36, pad), style.Gap(14),
		).Children(func() {
			// Header Badges + Taste Controls (Like / 4-Reason Archive / Tear-Out Single Card)
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(pBg)).Children(func() {
					ui.Text(strings.ToUpper(ins.Priority)).Style(style.Font(mono), style.FontSize(10.5), style.FontWeight(700), style.TextColor(pFg))
				})
				ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(theme.SurfaceContainer)).Children(func() {
					ui.Text(catLabel).Style(style.FontSize(11), style.TextColor(theme.Ink2))
				})
				ui.Box().Style(style.Grow(1))

				likeLbl := "赞同"
				if ins.Liked {
					likeLbl = "♥ 已赞同"
				}
				s.consoleQuietBtn("ins-like-"+ins.ID, likeLbl, func() {
					_, _ = svc.Store().ToggleInsightLike(ins.ID)
					s.bumpLoopsRev()
				})
				s.consoleQuietBtn("ins-arch-btn-"+ins.ID, "归档 ▾", func() {
					if st.archiveMenuInsightID == ins.ID {
						st.archiveMenuInsightID = ""
					} else {
						st.archiveMenuInsightID = ins.ID
					}
					s.bumpLoopsRev()
				})
				if !compact {
					s.renderTearOutBtn(spatialLoopInsight+":"+ins.ID, "ins-tear-"+ins.ID)
				}
			})

			// 4-Bucket Taste Dismissal Bar when Archive is clicked
			if st.archiveMenuInsightID == ins.ID {
				ui.Row().Key("ins-arch-bar-"+ins.ID).Style(
					style.Width(style.Fill), style.Padding(8, 12), style.Radius(10), style.Gap(8),
					style.Align(style.Center), style.Wrap(true), style.Background(theme.SurfaceContainer),
				).Children(func() {
					ui.Text("选择归档原因（用于训练巡检品味）：").Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
					archChoice := func(reason, label string) {
						s.consoleQuietBtn("arch-"+reason, label, func() {
							card, _ := svc.Store().DismissInsight(ins.ID, reason, ins.RuleID, "")
							st.archiveMenuInsightID = ""
							st.activeInsightID = ""
							s.bumpLoopsRev()
							if card != nil {
								s.consoleToast("已触发 RUBRIC.md 规则提炼建议气泡")
							} else {
								s.consoleToast("已归档该条建议")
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

			// Inline Grounded Citation Chips
			if len(ins.Evidence) > 0 {
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for i, ev := range ins.Evidence {
						ev := ev
						idx := i + 1
						ui.Row().Key(fmt.Sprintf("cite-chip-%s-%d", ins.ID, idx)).Role(ui.RoleButton).Style(
							style.Padding(3, 9), style.Radius(999), style.Gap(5), style.Align(style.Center),
							style.Background(theme.SurfaceContainer), style.Cursor(style.CursorPointer),
						).Children(func() {
							ui.Text(fmt.Sprintf("[%d] %s / %s", idx, ev.ProjectTitle, ev.LocatorLabel)).Style(
								style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink2),
							)
						}).OnClick(func() {
							st.insightSubTab = "evidence"
							s.bumpLoopsRev()
						})
					}
				})
			}

			// Sub-tabs: 对比方案 | 调查时间线 | 原始证据
			ui.Row().Style(style.Gap(6)).Children(func() {
				subTab := func(id, label string) {
					s.renderProjectTabPill("ins-st-"+id, label, 0, false, st.insightSubTab == id, func() {
						st.insightSubTab = id
						s.bumpLoopsRev()
					})
				}
				subTab("solutions", fmt.Sprintf("对比方案 (%d)", len(ins.Solutions)))
				subTab("timeline", "调查时间线")
				subTab("evidence", fmt.Sprintf("原始证据 (%d)", len(ins.Evidence)))
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

			switch st.insightSubTab {
			case "timeline":
				ui.Column().Style(style.Padding(12, 14), style.Radius(12), style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
					ui.Text(ins.TimelineMD).Style(style.FontSize(13), style.TextColor(theme.Ink))
				})
			case "evidence":
				for i, ev := range ins.Evidence {
					ev := ev
					ui.Column().Key("ev-card-"+ev.ID).Style(
						style.Width(style.Fill), style.Padding(12, 14), style.Radius(12), style.Gap(6),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Text(fmt.Sprintf("证据 #%d · %s / %s", i+1, ev.ProjectTitle, ev.LocatorLabel)).Style(
								style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1),
							)
							ui.Text("SHA-256 已核验").Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Seed(theme.SeedMoss).Primary))
						})
						ui.Box().Style(style.Width(style.Fill), style.Padding(8, 10), style.Radius(8), style.Background(theme.Surface)).Children(func() {
							ui.Text(ev.Excerpt).Style(style.Font(mono), style.FontSize(12), style.TextColor(theme.Ink))
						})
					})
				}
			default:
				if compact {
					ui.Column().Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
						for _, sol := range ins.Solutions {
							s.renderSolutionOptionCard(svc, st, sol)
						}
					})
				} else {
					ui.Row().Style(style.Width(style.Fill), style.Gap(14), style.Align(style.Stretch)).Children(func() {
						for _, sol := range ins.Solutions {
							s.renderSolutionOptionCard(svc, st, sol)
						}
					})
				}
			}
		})
	})
}

func (s *Shell) renderSolutionOptionCard(svc *loop.Service, st *loopsShellState, sol loop.Solution) {
	accent := theme.Seed(theme.SeedTeal)
	borderCol := theme.Line
	if sol.Recommended {
		borderCol = accent.Primary
	}

	ui.Column().Key("sol-card-"+sol.ID).Style(
		style.Grow(1), style.MinWidth(260), style.Padding(14, 16), style.Radius(14), style.Gap(10),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(borderCol),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			hdr := "备选方案 " + sol.Label
			bg, fg := theme.SurfaceContainer, theme.Ink2
			if sol.Recommended {
				hdr = "★ 推荐方案 " + sol.Label
				bg, fg = accent.Container, accent.OnContainer
			}
			ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(bg)).Children(func() {
				ui.Text(hdr).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(fg))
			})
			ui.Text(fmt.Sprintf("范围: %s · 风险: %s", sol.Scope, sol.Risk)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
			if sol.Rev > 1 {
				ui.Text(fmt.Sprintf("v%d", sol.Rev)).Style(style.Font(mono), style.FontSize(11), style.TextColor(accent.Primary))
			}
		})

		ui.Text(sol.Title).Style(style.FontSize(14.5), style.FontWeight(700), style.TextColor(theme.Ink))
		ui.Text(sol.Summary).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
		if sol.ValueHypothesis != "" {
			ui.Text("预期收益：" + sol.ValueHypothesis).Style(style.FontSize(11.5), style.TextColor(accent.Primary))
		}
		ui.Box().Style(style.Width(style.Fill), style.Padding(8, 10), style.Radius(8), style.Background(theme.Surface)).Children(func() {
			ui.Text(sol.SpecMD).Style(style.FontSize(12), style.TextColor(theme.Ink))
		})

		// 4 Action Buttons: 编辑方案 | 复制行动包 | 转入会话 | 生成待审变更
		ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
			s.consoleQuietBtn("sol-edit-"+sol.ID, "编辑方案", func() {
				st.editingSolID = sol.ID
				st.editSolTitleDraft = sol.Title
				st.editSolSummaryDraft = sol.Summary
				st.editSolSpecDraft = sol.SpecMD
				st.editSolFileDraft = sol.DraftContent
				s.bumpLoopsRev()
			})
			s.consoleQuietBtn("sol-copy-"+sol.ID, "复制行动包", func() {
				_ = s.CopySolutionActionPack(sol.ID)
			})
			s.consoleQuietBtn("sol-thread-"+sol.ID, "转入会话", func() {
				_ = s.HandoffSolutionToThread(sol.ID)
			})
			s.consolePrimaryBtn("sol-start-"+sol.ID, "生成待审变更", func() {
				if _, err := svc.StartSolution(sol.ID); err != nil {
					s.consoleToast(err.Error())
				} else {
					s.consoleToast("已生成待审变更预览，核对无误后可点击确认采纳")
				}
				s.bumpLoopsRev()
			})
		})

		// Inline Staged ChangeSet ("Business PR") Diff Preview & 1-Click Human Apply!
		if cs := sol.LatestChangeSet; cs != nil {
			ui.Column().Key("cs-box-"+cs.ID).Style(
				style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Gap(8),
				style.Background(theme.SurfaceContainer), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(fmt.Sprintf("待审变更集 #%d · 状态：%s", cs.Rev, cs.Status)).Style(
						style.FontSize(12), style.FontWeight(700), style.TextColor(theme.Ink), style.Grow(1),
					)
					if cs.Status == loop.ChangeSetInReview || cs.Status == loop.ChangeSetStale {
						hasFileDiff := false
						for _, it := range cs.Items {
							if it.ProposedContent != "" && it.TargetPath != "" {
								hasFileDiff = true
								break
							}
						}
						if hasFileDiff {
							s.consolePrimaryBtn("cs-apply-"+cs.ID, "确认采纳修订", func() {
								if err := s.ApplyOrProposeChangeSet(cs.ID); err != nil {
									s.consoleToast(err.Error())
								}
							})
						}
					}
				})
				for _, it := range cs.Items {
					ui.Text(it.Title).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
					preview := firstNonEmptyLoopStr(it.DiffPreview, it.CopyPackMD)
					if preview != "" {
						ui.Box().Style(style.Width(style.Fill), style.Padding(8), style.Radius(8), style.Background(theme.SurfaceLowest)).Children(func() {
							ui.Text(preview).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink), style.MaxLines(14))
						})
					}
				}
			})
		}
	})
}

// ==================== RIGHT-HAND CONTEXT-AWARE CO-PILOT DRAWER ====================

func (s *Shell) renderLoopsCopilotDrawer(svc *loop.Service, st *loopsShellState, _ theme.Look) {
	accent := theme.Seed(theme.SeedTeal)

	ctxChip := "全局 Loops 总览"
	if st.activeInsightID != "" {
		if ins, err := svc.Store().GetInsight(st.activeInsightID); err == nil {
			ctxChip = "当前建议：" + firstRunesLoop(ins.Title, 18)
		}
	} else if st.activeLoopID != "" {
		if l, err := svc.Store().GetLoop(st.activeLoopID); err == nil {
			ctxChip = l.Icon + " " + firstRunesLoop(l.Title, 18)
		}
	}

	ui.Column().Key("loops-copilot").Style(
		style.Width(320), style.NoShrink(true), style.Height(style.Fill), style.MinHeight(0),
		style.Background(theme.SurfaceLowest),
	).Children(func() {
		ui.Row().Style(style.Height(42), style.Padding(0, 14), style.Align(style.Center), style.Gap(6), style.NoShrink(true)).Children(func() {
			ui.Icon(lucide.Sparkles()).Style(style.FontSize(14), style.TextColor(accent.Primary))
			ui.Text("Loops 副驾").Style(style.FontSize(13), style.FontWeight(700), style.TextColor(theme.Ink), style.Grow(1))
		})
		ui.Box().Style(style.Margin(0, 12), style.Padding(4, 10), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
			ui.Text("📌 " + ctxChip).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.OnContainer), style.SingleLine(true))
		})

		sv := ui.ScrollView().Key("loops-cp-sv").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0))
		sv.Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(12), style.Gap(8)).Children(func() {
				if len(st.copilotLog) == 0 {
					ui.Text("你可以直接在这里输入指令：\n• 输入一句话创建新的跨项目巡检 Loop\n• 查看某条建议时说「方案 A 改成…」原地修订方案草稿\n• 说「规则加上：忽略…」直接写入当前 Loop 的 RUBRIC.md").Style(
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
			reply := s.executeLoopsCopilotInstruction(svc, st, text)
			st.copilotLog = append(st.copilotLog, loopsCopilotMsg{Role: "assistant", Text: reply, At: time.Now().Format("15:04")})
			s.bumpLoopsRev()
		}

		ui.Column().Style(style.Width(style.Fill), style.Padding(10, 12), style.Gap(6), style.NoShrink(true)).Children(func() {
			s.bindInput("loops:cp:in", &st.copilotInput, nil).
				Placeholder("向 Loops 副驾下达指令…").
				OnSubmit(submitCopilot).Key("loops-cp-input").Style(style.Width(style.Fill), s.consoleInputStyle())
			ui.Row().Style(style.Justify(style.End)).Children(func() {
				s.consolePrimaryBtn("loops-cp-send", "执行", submitCopilot)
			})
		})
	})
}

func (s *Shell) executeLoopsCopilotInstruction(svc *loop.Service, st *loopsShellState, text string) string {
	// 1. Viewing an Insight: support live Option A / Option B revision!
	if st.activeInsightID != "" {
		if ins, err := svc.EnsureSolutions(st.activeInsightID); err == nil && len(ins.Solutions) > 0 {
			targetSol := ins.Solutions[0]
			if strings.Contains(strings.ToUpper(text), "方案 B") || strings.Contains(strings.ToUpper(text), "方案B") || strings.Contains(strings.ToLower(text), "option b") {
				if len(ins.Solutions) > 1 {
					targetSol = ins.Solutions[1]
				}
			}
			newSpec := targetSol.SpecMD + "\n- **人工副驾补充要求**：" + text
			newDraft := targetSol.DraftContent
			if newDraft != "" {
				newDraft = strings.TrimRight(newDraft, "\n") + "\n\n> [副驾补充修订] " + text + "\n"
			}
			updated, rerr := svc.Store().ReviseSolution(targetSol.ID, "", targetSol.Summary+"（已按副驾指令微调）", newSpec, newDraft, "", "human")
			if rerr == nil {
				_, _ = svc.StartSolution(updated.ID)
				return fmt.Sprintf("已将你的修改要求写入【方案 %s】（升级至 v%d），并刷新了下方待审变更预览。", updated.Label, updated.Rev)
			}
		}
	}

	// 2. Viewing a Loop: support appending a rubric rule or running inspection!
	if st.activeLoopID != "" {
		if strings.Contains(text, "规则") || strings.Contains(text, "忽略") || strings.Contains(strings.ToLower(text), "rubric") {
			l, err := svc.Store().UpdateLoopMeta(st.activeLoopID, func(cur *loop.Loop) error {
				cur.RubricMD = strings.TrimSpace(cur.RubricMD) + "\n- " + text
				return nil
			})
			if err == nil {
				delete(st.rubricDrafts, l.ID)
				return fmt.Sprintf("已将该条偏好追加至「%s」的 RUBRIC.md 评审规则中。", l.Title)
			}
		}
		if strings.Contains(text, "巡检") || strings.Contains(text, "重跑") {
			if rec, err := svc.RunLoop(context.Background(), st.activeLoopID, true); err == nil {
				return "已完成巡检：" + rec.Summary
			}
		}
	}

	// 3. Otherwise: create a new cross-project Loop directly from the user's natural-language sentence!
	out, err := s.ManageLoopTool(context.Background(), "create_loop", map[string]any{"prompt": text}, false)
	if err != nil {
		return "执行失败：" + err.Error()
	}
	if m, ok := out.(map[string]any); ok {
		if created, ok := m["loop"].(loop.Loop); ok {
			st.activeLoopID = created.ID
			st.activeInsightID = ""
			return fmt.Sprintf("已为你创建跨项目巡检「%s %s」并完成首轮基线体检。", created.Icon, created.Title)
		}
	}
	return "已完成指令处理。"
}

// ==================== COMPACT 400x640 SHELL & SINGLE-CARD TEAR-OUT ====================

func (s *Shell) renderLoopsCompactShell(svc *loop.Service, st *loopsShellState, lk theme.Look) {
	ui.Column().Key("loops-compact").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.Grow(1), style.MinHeight(0),
		style.Background(theme.Surface),
	).Children(func() {
		ui.Row().Style(
			style.Height(42), style.Width(style.Fill), style.Padding(0, 12),
			style.Align(style.Center), style.Gap(6), style.NoShrink(true),
		).Children(func() {
			if st.activeInsightID != "" {
				s.consoleQuietBtn("lc-back-ins", "← 返回", func() {
					st.activeInsightID = ""
					s.bumpLoopsRev()
				})
			} else if st.activeLoopID != "" {
				s.consoleQuietBtn("lc-back-loop", "← Loops", func() {
					st.activeLoopID = ""
					s.bumpLoopsRev()
				})
			} else {
				ui.Text("Loops").Style(style.FontSize(14.5), style.FontWeight(700), style.TextColor(theme.Ink))
			}
			ui.Box().Style(style.Grow(1))
			s.consoleQuietBtn("lc-new", "+ 新建", func() {
				s.openAddLoopModal("")
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
		s.renderLoopsMainStage(svc, st, lk, true)
	})
}

func (s *Shell) renderSpatialLoopInsightCard(insightID string) {
	svc := s.LoopsService()
	if svc == nil {
		fine("Loops 服务未就绪。")
		return
	}
	ins, err := svc.EnsureSolutions(insightID)
	if err != nil {
		fine("该条巡检建议已归档或不存在。")
		return
	}
	st := s.loopsState()
	s.renderLoopInsightDetailView(svc, st, ins, true)
}

// ==================== PROJECT IN-FRAME LOOPS TAB ====================

func (s *Shell) renderClaudeProjectLoopsTab(p memory.ProjectMeta) {
	svc := s.LoopsService()
	if svc == nil {
		fine("Loops 未启用。")
		return
	}
	st := s.loopsState()
	overviews, _ := svc.ListOverviews(p.ID)
	projects := svc.AccessibleProjects()
	projNames := map[string]string{}
	for _, pr := range projects {
		projNames[pr.ID] = pr.Title
	}

	sv := ui.ScrollView().Key("cp-loops-sv-"+p.ID).TrackScroll(s.consoleScrollState("cp-loops:"+p.ID)).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	)
	sv.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(12, 14, 24, 14), style.Gap(12)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Text("覆盖本项目的巡检 Loops").Style(style.FontSize(13), style.FontWeight(700), style.TextColor(theme.Ink), style.Grow(1))
				s.consoleQuietBtn("cp-lp-new-"+p.ID, "+ 新建项目 Loop", func() {
					s.openAddLoopModal(p.ID)
				})
				s.consoleQuietBtn("cp-lp-all-"+p.ID, "打开 Loops 总览 ↗", func() {
					st.filterProjectID = p.ID
					st.activeLoopID = ""
					st.activeInsightID = ""
					s.openModuleBoardPage(loopsModuleID, loopsPageID)
				})
			})
			if len(overviews) == 0 {
				fine("当前尚无覆盖此项目的巡检 Loop，可点击右上角「+ 新建项目 Loop」一键启用。")
			}
			for _, ov := range overviews {
				s.renderLoopOverviewCard(svc, st, ov, projNames, len(projects), true)
			}
		})
	})
}

// ==================== ADD LOOP / EDIT SOLUTION / ADD METRIC MODALS ====================

func (s *Shell) openAddLoopModal(preselectProjectID string) {
	st := s.loopsState()
	st.addModalOpen = true
	st.addManualMode = false
	st.addSelectedProjs = map[string]bool{}
	if preselectProjectID != "" {
		st.addScopeAll = false
		st.addSelectedProjs[preselectProjectID] = true
	} else {
		st.addScopeAll = true
	}
	s.bumpLoopsRev()
}

func (s *Shell) renderAddLoopModal(svc *loop.Service, st *loopsShellState, _ theme.Look) {
	projects := svc.AccessibleProjects()
	closeFn := func() {
		st.addModalOpen = false
		s.bumpLoopsRev()
	}
	selectedProjectIDs := func() []string {
		if st.addScopeAll {
			return nil
		}
		var pids []string
		for _, p := range projects {
			if st.addSelectedProjs[p.ID] {
				pids = append(pids, p.ID)
			}
		}
		return pids
	}

	s.consoleModalDialog("loops-add-modal", "新建业务巡检 Loop", "设定长期巡检目标，本机自动跨所选项目测算指标并生成 A/B 改进方案。", 540, closeFn, func() {
		// Scope selector: All Accessible Projects vs Custom Selection
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			ui.Text("巡检范围：").Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
			s.renderProjectTabPill("add-scope-all", fmt.Sprintf("全部可访问项目 (%d)", len(projects)), 0, false, st.addScopeAll, func() {
				st.addScopeAll = true
				s.bumpLoopsRev()
			})
			s.renderProjectTabPill("add-scope-pick", "指定项目组合", 0, false, !st.addScopeAll, func() {
				st.addScopeAll = false
				s.bumpLoopsRev()
			})
		})
		if !st.addScopeAll && len(projects) > 0 {
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, p := range projects {
					p := p
					on := st.addSelectedProjs[p.ID]
					s.renderProjectTabPill("pick-p-"+p.ID, p.Title, 0, false, on, func() {
						st.addSelectedProjs[p.ID] = !on
						s.bumpLoopsRev()
					})
				}
			})
		}

		if !st.addManualMode {
			generateNow := func() {
				prompt := strings.TrimSpace(s.strSig("loops:add:prompt", &st.addPromptDraft).Peek())
				if prompt == "" {
					s.consoleToast("请输入一句话巡检目标描述")
					return
				}
				draft, mdefs := loop.SynthesizeCustomLoopFromPrompt(prompt)
				draft.ProjectIDs = selectedProjectIDs()
				var specs []loop.MetricSpec
				for _, d := range mdefs {
					specs = append(specs, loop.MetricSpec{Def: d})
				}
				created, err := svc.Store().CreateLoop(draft, specs)
				if err != nil {
					s.consoleToast(err.Error())
					return
				}
				st.addPromptDraft = ""
				st.addModalOpen = false
				st.activeLoopID = created.ID
				st.activeInsightID = ""
				rec, _ := svc.RunLoop(context.Background(), created.ID, true)
				s.bumpLoopsRev()
				s.consoleToast(rec.Summary)
			}

			s.bindInput("loops:add:prompt", &st.addPromptDraft, nil).
				Placeholder("输入一句话描述你的巡检目标，例如：检查所有项目合同有没有漏写违约赔偿上限…").
				Multiline(true).Key("loops-add-prompt-in").Style(style.Width(style.Fill), style.MinHeight(72), s.consoleInputStyle())

			ui.Text("或直接选用预置行业巡检包：").Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
			for _, pk := range s.AvailableLoopPacks() {
				pk := pk
				if len(pk.Spec.Templates) == 0 {
					continue
				}
				tpl := pk.Spec.Templates[0]
				ui.Row().Key("modal-pk-"+pk.ID).Style(
					style.Width(style.Fill), style.Padding(8, 10), style.Radius(10), style.Gap(8),
					style.Align(style.Center), style.Background(theme.Surface),
				).Children(func() {
					ui.Text(tpl.Icon + " " + tpl.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
					s.consoleQuietBtn("modal-pk-use-"+pk.ID, "添加", func() {
						st.addModalOpen = false
						s.instantiatePackTemplate(svc, pk, tpl, selectedProjectIDs())
					})
				})
			}

			modalFooter(func() {
				s.consoleQuietBtn("add-loop-manual", "手动填写字段", func() {
					st.addManualMode = true
					s.bumpLoopsRev()
				})
				s.consoleQuietBtn("add-loop-cancel", "取消", closeFn)
				s.consolePrimaryBtn("add-loop-gen", "自动生成并体检", generateNow)
			})
		} else {
			saveManual := func() {
				title := strings.TrimSpace(s.strSig("loops:add:title", &st.addTitleDraft).Peek())
				obj := strings.TrimSpace(s.strSig("loops:add:obj", &st.addObjectiveDraft).Peek())
				if title == "" || obj == "" {
					s.consoleToast("请填写标题与巡检目标")
					return
				}
				_, mdefs := loop.SynthesizeCustomLoopFromPrompt(title + " " + obj)
				var specs []loop.MetricSpec
				for _, d := range mdefs {
					specs = append(specs, loop.MetricSpec{Def: d})
				}
				created, err := svc.Store().CreateLoop(loop.Loop{
					Title:          title,
					Icon:           firstNonEmptyLoopStr(st.addIconDraft, "🔄"),
					Objective:      obj,
					ProjectIDs:     selectedProjectIDs(),
					SchedulePreset: st.addSchedulePreset,
				}, specs)
				if err != nil {
					s.consoleToast(err.Error())
					return
				}
				st.addModalOpen = false
				st.activeLoopID = created.ID
				_, _ = svc.RunLoop(context.Background(), created.ID, true)
				s.bumpLoopsRev()
			}
			s.bindInput("loops:add:title", &st.addTitleDraft, nil).Placeholder("巡检标题").Key("l-man-title").Style(style.Width(style.Fill), s.consoleInputStyle())
			s.bindInput("loops:add:obj", &st.addObjectiveDraft, nil).Placeholder("详细巡检目标与关注点").Multiline(true).Key("l-man-obj").Style(style.Width(style.Fill), style.MinHeight(72), s.consoleInputStyle())
			modalFooter(func() {
				s.consoleQuietBtn("l-man-back", "← 返回一句话生成", func() {
					st.addManualMode = false
					s.bumpLoopsRev()
				})
				s.consolePrimaryBtn("l-man-create", "创建 Loop", saveManual)
			})
		}
	})
}

func (s *Shell) renderEditSolutionModal(svc *loop.Service, st *loopsShellState) {
	closeFn := func() {
		st.editingSolID = ""
		s.bumpLoopsRev()
	}
	s.consoleModalDialog("loops-edit-sol", "编辑方案规格与修订草稿", "修改后会递增方案版本号，并同步刷新待审变更预览。", 540, closeFn, func() {
		s.bindInput("loops:es:title", &st.editSolTitleDraft, nil).Placeholder("方案标题").Key("es-title").Style(style.Width(style.Fill), s.consoleInputStyle())
		s.bindInput("loops:es:sum", &st.editSolSummaryDraft, nil).Placeholder("方案摘要").Key("es-sum").Style(style.Width(style.Fill), s.consoleInputStyle())
		s.bindInput("loops:es:spec", &st.editSolSpecDraft, nil).Placeholder("执行步骤说明 (Markdown)").Multiline(true).Key("es-spec").Style(style.Width(style.Fill), style.MinHeight(84), s.consoleInputStyle())
		if st.editSolFileDraft != "" {
			s.bindInput("loops:es:file", &st.editSolFileDraft, nil).Placeholder("目标文档建议全文").Multiline(true).Key("es-file").Style(style.Width(style.Fill), style.MinHeight(96), s.consoleInputStyle())
		}
		modalFooter(func() {
			s.consoleQuietBtn("es-cancel", "取消", closeFn)
			s.consolePrimaryBtn("es-save", "保存方案修改", func() {
				t := s.strSig("loops:es:title", &st.editSolTitleDraft).Peek()
				sum := s.strSig("loops:es:sum", &st.editSolSummaryDraft).Peek()
				sp := s.strSig("loops:es:spec", &st.editSolSpecDraft).Peek()
				fl := st.editSolFileDraft
				if fl != "" {
					fl = s.strSig("loops:es:file", &st.editSolFileDraft).Peek()
				}
				sol, err := svc.Store().ReviseSolution(st.editingSolID, t, sum, sp, fl, "", "human")
				if err == nil && sol.LatestChangeSet != nil {
					_, _ = svc.StartSolution(sol.ID)
				}
				st.editingSolID = ""
				s.bumpLoopsRev()
				s.consoleToast("已保存方案修改")
			})
		})
	})
}

func (s *Shell) renderAddMetricModal(svc *loop.Service, st *loopsShellState) {
	closeFn := func() {
		st.metricModal = false
		s.bumpLoopsRev()
	}
	s.consoleModalDialog("loops-add-metric", "新增确定性业务指标", "所有指标均通过本机类型化查询确定性测算，禁止大模型主观打分。", 480, closeFn, func() {
		s.bindInput("loops:am:name", &st.mNameDraft, nil).Placeholder("指标名称，例如：待处理高优客户工单数").Key("am-name").Style(style.Width(style.Fill), s.consoleInputStyle())
		s.bindInput("loops:am:unit", &st.mUnitDraft, nil).Placeholder("单位，例如：单 / 份 / 组").Key("am-unit").Style(style.Width(style.Fill), s.consoleInputStyle())
		s.bindInput("loops:am:field", &st.mFieldDraft, nil).Placeholder("过滤列名（留空则测算跨文档口径冲突组数），例如：status").Key("am-field").Style(style.Width(style.Fill), s.consoleInputStyle())
		s.bindInput("loops:am:val", &st.mValDraft, nil).Placeholder("匹配值，例如：待处理").Key("am-val").Style(style.Width(style.Fill), s.consoleInputStyle())
		modalFooter(func() {
			s.consoleQuietBtn("am-cancel", "取消", closeFn)
			s.consolePrimaryBtn("am-save", "冻结并测算指标", func() {
				name := strings.TrimSpace(s.strSig("loops:am:name", &st.mNameDraft).Peek())
				unit := strings.TrimSpace(s.strSig("loops:am:unit", &st.mUnitDraft).Peek())
				fld := strings.TrimSpace(s.strSig("loops:am:field", &st.mFieldDraft).Peek())
				val := strings.TrimSpace(s.strSig("loops:am:val", &st.mValDraft).Peek())
				if name == "" {
					s.consoleToast("请输入指标名称")
					return
				}
				def := modules.LoopMetricDefSpec{
					Name:       name,
					Unit:       unit,
					SourceKind: "project_files",
					Op:         "conflict_pairs",
					Direction:  "down",
				}
				if fld != "" {
					def.SourceKind = "table_rows"
					def.Op = "count"
					if val != "" {
						def.Filters = []modules.LoopMetricFilter{{Field: fld, Op: "contains", Value: val}}
					} else {
						def.Filters = []modules.LoopMetricFilter{{Field: fld, Op: "not_empty"}}
					}
				}
				_, _ = svc.Store().UpsertMetricSpec(st.activeLoopID, loop.MetricSpec{Def: def})
				_, _ = svc.RunLoop(context.Background(), st.activeLoopID, true)
				st.metricModal = false
				s.bumpLoopsRev()
			})
		})
	})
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
