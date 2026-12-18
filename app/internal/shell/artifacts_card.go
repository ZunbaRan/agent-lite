package shell

import (
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/artifact"
	"agentlite/internal/card"
	"agentlite/internal/plugin"
	"agentlite/internal/theme"
)

// reopenArtifactCardSync re-pops a saved standalone Interactive UI card
// synchronously on the main UI thread without spawning duplicate windows or
// firing redundant full-Console rebuilds mid-entrance.
func (s *Shell) reopenArtifactCardSync(c card.Card) *fragment {
	title := strings.TrimSpace(c.Title)
	if title != "" {
		for _, f := range s.frags.open {
			if f.pinnedCard != nil && strings.TrimSpace(f.pinnedCard.Title) == title && len(f.pinnedCard.Blocks) == len(c.Blocks) {
				if f.stowed || f.autoStow {
					s.restoreCard(f)
				} else if f.win != nil {
					s.frags.z++
					f.z = s.frags.z
					f.win.Show()
					s.toLayer(f.win)
				}
				return f
			}
		}
	}
	cp := c
	cp.PoppedOut = false
	cp.State = nil
	return s.pinCard(&cp)
}

// ReopenArtifactCard re-pops a saved standalone Interactive UI card onto the
// desktop from the main UI thread (invoked by UI or artifact_manage MCP tool).
func (s *Shell) ReopenArtifactCard(c card.Card) {
	s.onMain(func() {
		s.reopenArtifactCardSync(c)
	})
}

// artifactsCardView renders the unified `builtin:artifacts` desktop card covering
// Agent Lite's 3 canonical Artifact categories:
//  1. Apps & Boards (Mobile-App-Mode + Splittable Boards; Built-in read-only vs Custom API-backed)
//  2. Standalone Interactive UI Cards (auto-persisted from show_card in chat)
//  3. Formal Deliverable Files (projects/<id>/deliverables/ & artifacts/files/)
//
// Strictly excludes background worker scratch files (sessions/*/bg_artifacts/result.md),
// Connectors (builtin:connectors), and Calendar/Todo/Reminder system tools.
func (f *fragment) artifactsCardView() {
	s := f.s
	if f.fields == nil {
		f.fields = map[string]string{}
	}
	seed := theme.Seed(theme.SeedIris)
	teal := theme.Seed(theme.SeedTeal)
	moss := theme.Seed(theme.SeedMoss)

	ui.Column().Key("art-root").Style(style.Grow(1), style.MinHeight(0), style.Gap(10)).Children(func() {
		lookDynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()
			tab := f.filter // 0=全部, 1=应用, 2=卡片, 3=文档, 4=表格
			if tab < 0 || tab > 4 {
				tab = 0
			}
			segSeed("art-tabs", seed, tab, func(next int) {
				f.filter = next
				s.invalidate()
			},
				s.tr("全部", "All"),
				s.tr("应用", "Apps"),
				s.tr("卡片", "Cards"),
				s.tr("文档", "Docs"),
				s.tr("表格", "Tables"),
			)

			// Search input
			qDraft := f.query
			s.bindInput(f.inst+":art-q", &qDraft, func(v string) {
				f.query = v
				s.invalidate()
			}).Placeholder(s.tr("搜索应用、卡片、文档或表格…", "Search apps, cards, docs, or tables…")).
				Key("art-search").Label(s.tr("搜索成果", "Search artifacts")).Style(fieldStyle())

			// Project filter pills
			var projIDs []string
			if s.mem != nil {
				for _, p := range s.mem.ListProjects(false) {
					projIDs = append(projIDs, p.ID)
				}
			}
			if len(projIDs) > 0 {
				projFilter := f.fields["art_proj"]
				ui.Row().Style(style.Gap(5), style.Wrap(true)).Children(func() {
					allBg, allFg := theme.Paper2, theme.Ink2
					if projFilter == "" {
						allBg, allFg = seed.Container, seed.Primary
					}
					ui.Box().Key("art-p-all").Style(style.Padding(2, 8), style.Radius(999), style.Background(allBg), style.Cursor(style.CursorPointer)).
						Role(ui.RoleButton).Label("All projects").Children(func() {
						ui.Text(s.tr("全部项目", "All")).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(allFg), style.SingleLine(true))
					}).OnClick(func() {
						f.fields["art_proj"] = ""
						s.invalidate()
					})
					for _, pid := range projIDs {
						pid := pid
						bg, fg := theme.Paper2, theme.Ink2
						if projFilter == pid {
							bg, fg = seed.Container, seed.Primary
						}
						ui.Box().Key("art-p-"+pid).Style(style.Padding(2, 8), style.Radius(999), style.Background(bg), style.Cursor(style.CursorPointer)).
							Role(ui.RoleButton).Label(pid).Children(func() {
							ui.Text("#"+pid).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
						}).OnClick(func() {
							f.fields["art_proj"] = pid
							s.invalidate()
						})
					}
				})
			}
		})

		ui.ScrollView().Key("art-scroll").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
			lookDynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				tab := f.filter
				if tab < 0 || tab > 4 {
					tab = 0
				}
				projFilter := f.fields["art_proj"]
				q := strings.ToLower(strings.TrimSpace(f.query))
				wsRoot := ""
				if s.mem != nil {
					wsRoot = s.mem.Root()
				}
				var activeProj string
				if mounts := s.SessionMountedProjects(s.sess.activeID); len(mounts) > 0 {
					activeProj = mounts[0]
				}

				ui.Column().Style(style.Gap(10), style.Padding(0, 8, 12, 0)).Children(func() {
					// 1. APPS & BOARDS
					if tab == 0 || tab == 1 {
						f.artifactAppsSection(projFilter, q, activeProj, seed, teal)
					}
					// 2. STANDALONE INTERACTIVE UI CARDS
					if tab == 0 || tab == 2 {
						f.artifactCardsSection(projFilter, q, activeProj, seed)
					}
					// 3. FORMAL DELIVERABLE FILES (docs & tables; diffs/patches/bg_artifacts excluded)
					if tab == 0 || tab == 3 || tab == 4 {
						kindFilter := ""
						if tab == 3 {
							kindFilter = "doc"
						} else if tab == 4 {
							kindFilter = "table"
						}
						f.versionedArtifacts(projFilter, q, kindFilter)
						f.artifactFilesSection(wsRoot, projFilter, q, kindFilter, moss)
					}
					ui.Text(s.tr("注：代码 Diff、后台过程底稿与连接器不纳入成果库。", "Note: code diffs, worker scratch drafts, and Connectors stay outside Artifacts.")).
						Style(style.FontSize(10), style.TextColor(theme.Ink3), style.LineHeight(1.38))
				})
			})
		})
	})
}

func (f *fragment) artifactAppsSection(projFilter, q, activeProj string, seed, teal theme.SeedPalette) {
	s := f.s
	if s.plugins == nil {
		return
	}
	var items []plugin.Plugin
	for _, p := range s.plugins.All() {
		// Exclude system infra cards & independent Connectors from Apps Artifacts.
		if p.Builtin && p.Manifest.Category == plugin.CategorySystem {
			continue
		}
		taggedProj := ""
		if s.data != nil && s.data.Artifacts != nil {
			taggedProj = s.data.Artifacts.AppProject(p.Manifest.ID)
		}
		if projFilter != "" && taggedProj != projFilter {
			continue
		}
		if q != "" {
			hay := strings.ToLower(p.Manifest.ID + " " + p.Manifest.Name + " " + p.Manifest.Description + " " + taggedProj)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		items = append(items, p)
	}
	// Put custom API-backed Apps/Boards first, then built-in Apps.
	slices.SortStableFunc(items, func(a, b plugin.Plugin) int {
		if a.Builtin != b.Builtin {
			if !a.Builtin {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Manifest.Name, b.Manifest.Name)
	})

	lab(fmt.Sprintf(s.tr("应用（%d）", "APPS (%d)"), len(items)))
	if len(items) == 0 {
		emptyState(s.tr("当前筛选下暂无应用。", "No matching apps."))
		return
	}
	for _, p := range items {
		p := p
		isBoard := p.Manifest.Board != nil
		if !isBoard && p.Manifest.PrimaryView != "" {
			if bp, _ := s.findBlueprint(p.Manifest.PrimaryView); bp != nil {
				isBoard = true
			}
		}
		taggedProj := ""
		if s.data != nil && s.data.Artifacts != nil {
			taggedProj = s.data.Artifacts.AppProject(p.Manifest.ID)
		}
		formLbl := s.tr("类手机 App", "Mobile App")
		formBg, formFg := theme.Elevated, theme.Ink2
		if isBoard {
			formLbl = s.tr("Board · 可拆分", "Splittable Board")
			formBg, formFg = teal.Container, teal.Primary
		}
		ownerLbl := s.tr("自定义 · 对接接口", "Custom · API")
		ownerBg, ownerFg := seed.Container, seed.Primary
		if p.Builtin {
			ownerLbl = s.tr("内置 · 不可改", "Built-in · Locked")
			ownerBg, ownerFg = theme.Paper3, theme.Ink3
		}

		ui.Column().Key("art-app-"+p.Manifest.ID).Style(
			style.Padding(10, 12), style.Radius(14), style.Gap(5),
			style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
				appName, appDesc := s.appDisplay(p)
				ui.Icon(s.appIcon(p.Manifest.PrimaryView)).Style(style.FontSize(14), style.TextColor(seed.Primary), style.NoShrink(true))
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(5), style.Align(style.Center), style.Wrap(true)).Children(func() {
						ui.Text(appName).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
						statusPill(formLbl, formBg, formFg)
						statusPill(ownerLbl, ownerBg, ownerFg)
						if taggedProj != "" {
							statusPill("#"+taggedProj, theme.Elevated, theme.Ink2)
						}
					})
					if appDesc != "" {
						ui.Text(oneLine(appDesc, 120)).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
					}
				})
			})
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Grow(1))
				if !p.Builtin && activeProj != "" && taggedProj != activeProj {
					mini("art-app-tag-"+p.Manifest.ID, fmt.Sprintf(s.tr("归入 #%s", "Tag #%s"), activeProj)).OnClick(func() {
						if s.data != nil && s.data.Artifacts != nil {
							_ = s.data.Artifacts.AssignAppProject(p.Manifest.ID, activeProj)
							s.invalidate()
						}
					})
				}
				if p.Manifest.PrimaryView != "" {
					if p.Builtin {
						if sid, ok := s.builtinFragmentToSurface(p.Manifest.PrimaryView); ok {
							mini("art-app-board-"+p.Manifest.ID, s.tr("在看板打开", "In Board")).OnClick(func() {
								_ = s.DockSurfaceToBoard(sid)
							})
						}
					}
					mini("art-app-open-"+p.Manifest.ID, s.tr("打开", "Open")).OnClick(func() {
						s.openAppManual(p.Manifest.ID, "user")
					})
				}
			})
		})
	}
}

func (f *fragment) artifactCardsSection(projFilter, q, activeProj string, seed theme.SeedPalette) {
	s := f.s
	var cards []apps.CardArtifact
	if s.data != nil && s.data.Artifacts != nil {
		cards = s.data.Artifacts.ListCards(projFilter, q)
	}
	lab(fmt.Sprintf(s.tr("卡片（%d）", "CARDS (%d)"), len(cards)))
	if len(cards) == 0 {
		emptyState(s.tr("暂无独立卡片 · 对话流中生成的图表、对比表、方案与清单卡片会自动沉淀在此。", "No standalone cards yet — Interactive UI cards generated in chat are saved here automatically."))
		return
	}
	for _, ca := range cards {
		ca := ca
		cSeed := theme.Seed(ca.Tone)
		ui.Column().Key("art-card-"+ca.ID).Style(
			style.Padding(10, 12), style.Radius(14), style.Gap(6),
			style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Width(4), style.Height(26), style.Radius(2), style.Background(cSeed.Primary), style.NoShrink(true))
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
						ui.Text(ca.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
						if ca.ProjectID != "" {
							statusPill("#"+ca.ProjectID, cSeed.Container, cSeed.Primary)
						}
					})
					meta := ca.UpdatedAt.Format("01-02 15:04")
					if len(ca.BlockTypes) > 0 {
						meta += " · " + strings.Join(ca.BlockTypes, " / ")
					}
					ui.Text(meta).Style(style.Font(mono), style.FontSize(10), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
			})
			ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Grow(1))
				if activeProj != "" && ca.ProjectID != activeProj {
					mini("art-ctag-"+ca.ID, fmt.Sprintf(s.tr("归入 #%s", "Tag #%s"), activeProj)).OnClick(func() {
						_, _ = s.data.Artifacts.AssignCardProject(ca.ID, activeProj)
						s.invalidate()
					})
				}
				mini("art-cloc-"+ca.ID, s.tr("定位", "Locate")).OnClick(func() {
					s.ShowConsole("artifact-locate")
					s.locateArtifactCard(ca)
				})
				mini("art-ccopy-"+ca.ID, s.tr("复制", "Copy")).OnClick(func() {
					s.copyText(formatCardPlainText(&ca.Card))
					s.toast(s.tr("已复制卡片内容", "Copied card text"))
				})
				ui.Row().Key("art-cpop-"+ca.ID).Style(
					style.Width(24), style.Height(24), style.Radius(999),
					style.Align(style.Center), style.Justify(style.Center),
					style.Background(seed.Primary), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("重新弹出", "Reopen")).Tooltip(s.tr("弹出为独立桌面卡片", "Pop out as desktop card")).Children(func() {
					ui.Icon(lucide.ArrowUpRight()).Style(style.FontSize(12), style.TextColor(seed.OnPrimary), style.NoShrink(true))
				}).OnClick(func() {
					cp := ca.Card
					cp.PoppedOut = false
					cp.State = nil
					s.pinCard(&cp)
				})
				mini("art-cdel-"+ca.ID, s.tr("删除", "Del")).OnClick(func() {
					_ = s.data.Artifacts.DeleteCard(ca.ID)
					s.invalidate()
				})
			})
		})
	}
}

func (f *fragment) artifactFilesSection(wsRoot, projFilter, q, kindFilter string, moss theme.SeedPalette) {
	s := f.s
	var files []apps.FileArtifact
	if s.data != nil && s.data.Artifacts != nil {
		for _, fa := range s.data.Artifacts.ListFiles(wsRoot, projFilter, q) {
			if isExcludedArtifactFile(fa) {
				continue
			}
			if kindFilter != "" && classifyFileArtifact(fa) != kindFilter {
				continue
			}
			files = append(files, fa)
		}
	}
	sectionTitle := fmt.Sprintf(s.tr("文档与表格（%d）", "DOCS & TABLES (%d)"), len(files))
	if kindFilter == "doc" {
		sectionTitle = fmt.Sprintf(s.tr("文档（%d）", "DOCS (%d)"), len(files))
	} else if kindFilter == "table" {
		sectionTitle = fmt.Sprintf(s.tr("表格（%d）", "TABLES (%d)"), len(files))
	}
	lab(sectionTitle)
	if len(files) == 0 {
		emptyState(s.tr("暂无匹配文件 · 写入 projects/<项目>/deliverables/ 或通过成果库归档的文档和表格会出现在这里。", "No formal deliverable files yet."))
		return
	}
	for _, fa := range files {
		fa := fa
		ui.Column().Key("art-file-"+fa.ID).Style(
			style.Padding(10, 12), style.Radius(14), style.Gap(5),
			style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
				ui.Icon(lucide.FileText()).Style(style.FontSize(14), style.TextColor(moss.Primary), style.NoShrink(true))
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
						ui.Text(fa.Name).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
						if fa.ProjectID != "" {
							statusPill("#"+fa.ProjectID, moss.Container, moss.Primary)
						}
					})
					ui.Text(fmt.Sprintf("%s · %d B · %s", fa.ModTime.Format("01-02 15:04"), fa.Size, fa.Path)).
						Style(style.Font(mono), style.FontSize(9.5), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
			})
			ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Grow(1))
				mini("art-floc-"+fa.ID, s.tr("定位", "Locate")).OnClick(func() {
					s.ShowConsole("artifact-locate")
					s.locateArtifactFile(fa)
				})
				mini("art-fprev-"+fa.ID, s.tr("预览", "Preview")).OnClick(func() { _ = s.artifacts().Open(OpenArtifactIntent{Path: fa.Path, Origin: "library"}) })
				if runtime.GOOS == "darwin" {
					mini("art-freveal-"+fa.ID, "Finder").OnClick(func() {
						_ = exec.Command("open", "-R", fa.Path).Start()
					})
				}
				mini("art-fpath-"+fa.ID, s.tr("复制路径", "Path")).OnClick(func() {
					s.copyText(fa.Path)
					s.toast(s.tr("已复制路径", "Copied path"))
				})
				mini("art-fdel-"+fa.ID, s.tr("删除", "Del")).OnClick(func() {
					if err := s.data.Artifacts.DeleteFile(wsRoot, fa.Path); err != nil {
						s.toast(err.Error())
					}
					s.invalidate()
				})
			})
		})
	}
}

func (f *fragment) versionedArtifacts(project, q, filter string) {
	s := f.s
	if s.artifactSvc == nil {
		return
	}
	list, err := s.artifactSvc.List(artifact.ListFilter{ProjectID: project, Query: q})
	if err != nil {
		fine(err.Error())
		return
	}
	first := true
	for _, a := range list {
		if a.SessionID != "" && a.SessionID != s.activeSessID() {
			continue
		}
		kind := artifactKind(a)
		if filter != "" && (filter == "table") != (kind == "csv" || kind == "xlsx") {
			continue
		}
		if first {
			lab(s.tr("版本化成果", "Versioned artifacts"))
			first = false
		}
		ui.Row().Key("artifact-list-"+a.ID).Role(ui.RoleButton).Label(a.Title).Style(style.Padding(10), style.Radius(10), style.Gap(6), style.Align(style.Center), style.Cursor(style.CursorPointer), style.Background(theme.Paper2), style.Hover(style.Background(theme.SurfaceHigh))).Children(func() {
			ui.Text(a.Title).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true), style.FontWeight(600), style.TextColor(theme.Ink))
			fine(strings.ToUpper(kind))
			statusPill(a.State, theme.SecContainer, theme.OnSecContainer)
		}).OnClick(func() {
			_ = s.artifacts().Open(OpenArtifactIntent{ArtifactID: a.ID, Origin: "library", Host: HostBoard})
		})
	}
}
