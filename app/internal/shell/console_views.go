package shell

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// ==================== DEVELOPER-OWNED BUSINESS EXTENSION REGISTRY ====================
// These slots are authored and maintained strictly by the developer (NOT user
// no-code builders or AI self-generated layouts). Each business module plugs
// cleanly into bounded slots in Projects and File Space while the universal base
// shell stays untouched.

type consoleDomainModule struct {
	ID      string
	Name    string
	Badge   string
	Seed    string // micro-dot accent only (Quiet M3E)
	Summary string
}

type consoleBusinessFolder struct {
	ID          string
	DomainID    string
	Name        string
	UploadGuide string
	AgentGuide  string
}

var consoleDomainModules = []consoleDomainModule{
	{ID: "product-dev", Name: "产品研发", Badge: "产品研发", Seed: theme.SeedSlate, Summary: "挂载研发迭代指标、代码 PR 影响面与发布检查单"},
	{ID: "client-delivery", Name: "客户交付", Badge: "客户交付", Seed: theme.SeedTeal, Summary: "挂载里程碑验收进度、交付物台账与阻塞风险提示"},
	{ID: "growth-campaign", Name: "增长与内容", Badge: "增长与内容", Seed: theme.SeedMoss, Summary: "挂载内容排期、投放素材复用与品牌口径检查"},
	{ID: "general", Name: "通用底座", Badge: "通用底座", Seed: theme.SeedRose, Summary: "纯通用项目视图（概览、文件、规则），不挂载专属业务面板"},
}

var consoleBusinessFolders = []consoleBusinessFolder{
	{
		ID:          "bm-brand",
		DomainID:    "growth-campaign",
		Name:        "品牌 Logo 与 VI",
		UploadGuide: "上传最新矢量 SVG / 透明 PNG Logo、品牌色板与字体规范，统一全员对外物料视觉源头。",
		AgentGuide:  "生成海报、官网文案或对外 PPT 时，优先引用本目录最新版本，禁止自行捏造 Logo 或配色。",
	},
	{
		ID:          "bm-marketing",
		DomainID:    "growth-campaign",
		Name:        "营销素材与案例",
		UploadGuide: "存放已过审的客户案例页、主视觉 banner、产品截图与标准对外介绍口径。",
		AgentGuide:  "撰写推广文案或客户方案时仅引用已过审案例，涉及数据指标须附原文件名出处。",
	},
	{
		ID:          "bm-arch",
		DomainID:    "product-dev",
		Name:        "产品架构与规范",
		UploadGuide: "沉淀接口契约、扩展槽边界说明、设计规范与发布检查单模板。",
		AgentGuide:  "评审 PR 或规划新模块时先核对本目录契约，发现破坏性变更立即标红预警。",
	},
	{
		ID:          "bm-delivery",
		DomainID:    "client-delivery",
		Name:        "标准交付与验收模板",
		UploadGuide: "放置标准 SLA、私有化部署清单与客户终验签字单模板。",
		AgentGuide:  "起草客户交付件前自动对齐本目录模板结构，缺失验收项自动写入待办提醒。",
	},
}

func findConsoleDomain(kind string) consoleDomainModule {
	for _, m := range consoleDomainModules {
		if m.ID == kind {
			return m
		}
	}
	return consoleDomainModules[len(consoleDomainModules)-1]
}

// ==================== SHARED QUIET M3E PAGE WRAPPER ====================

func (s *Shell) consolePage(key, title, subtitle string, rightActions func(), body func()) {
	ui.ScrollView().Key(key).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.Paper)).Children(func() {
		ui.Column().Style(
			style.MaxWidth(1040), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
			style.Padding(24, 28, 36, 28), style.Gap(18),
		).Children(func() {
			ui.Row().Style(style.Align(style.End), style.Gap(12)).Children(func() {
				ui.Column().Style(style.Gap(4), style.Grow(1), style.MinWidth(0)).Children(func() {
					ui.Text(title).Style(
						style.Font(theme.Display), style.FontSize(22), style.FontWeight(800),
						style.LetterSpacing(-0.4), style.TextColor(theme.Ink),
					)
					if subtitle != "" {
						ui.Text(subtitle).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
					}
				})
				if rightActions != nil {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(rightActions)
				}
			})
			body()
		})
	})
}

func (s *Shell) consoleCard(key string, body func()) ui.Element {
	el := ui.Column().Key(key).Style(
		style.Padding(16, 18), style.Radius(16), style.Gap(10),
		style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
	)
	el.Children(body)
	return el
}

func (s *Shell) consolePrimaryBtn(key, label string, onClick func()) ui.Element {
	accent := s.consoleAccent()
	return ui.Box().Key(key).Style(
		style.Padding(6, 14), style.Radius(10), style.Background(accent.Primary),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(accent.OnPrimary), style.SingleLine(true))
	}).OnClick(onClick)
}

// ==================== VIEW: PROJECTS LIST + BUSINESS EXTENSION SLOT ====================

func (s *Shell) consoleProjectsView() {
	accent := s.consoleAccent()
	var projects []memory.ProjectMeta
	if s.mem != nil {
		projects = s.mem.ListProjects(false)
	}

	s.consolePage("c-projects", s.tr("项目", "Projects"),
		s.tr("统一通用项目底座，按开发者预置的业务扩展槽（project.businessPanel）呈现专属工作区。", "Universal project base with developer-owned project.businessPanel extension slots."),
		func() {
			ui.Box().Key("c-new-proj-btn").Style(
				style.Padding(7, 14), style.Radius(10), style.Background(accent.Primary),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("新建项目", "New Project")).Children(func() {
				ui.Text(s.tr("+ 新建项目", "+ New Project")).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(accent.OnPrimary))
			}).OnClick(func() {
				s.console.newProjOpen = !s.console.newProjOpen
				s.invalidate()
			})
		},
		func() {
			// Inline New Project Creator Card
			if s.console.newProjOpen {
				nameSig := s.strSig("console:newproj:name", &s.console.newProjName)
				descSig := s.strSig("console:newproj:desc", &s.console.newProjDesc)
				s.consoleCard("c-newproj-form", func() {
					ui.Text(s.tr("新建项目空间", "Create Project Space")).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(theme.Ink))
					ui.Row().Style(style.Gap(10)).Children(func() {
						ui.TextInput(nameSig).Placeholder(s.tr("项目名称（如：Nova v2.0 改版）", "Project title")).Style(
							style.Grow(1), style.Height(34), style.Padding(0, 10), style.Radius(10),
							style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
						)
						ui.TextInput(descSig).Placeholder(s.tr("一句话目标说明（可选）", "Short summary (optional)")).Style(
							style.Grow(1), style.Height(34), style.Padding(0, 10), style.Radius(10),
							style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
						)
					})
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("业务模块槽：", "Domain module:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
						for _, dm := range consoleDomainModules {
							dm := dm
							active := s.console.newProjKind == dm.ID
							bg, fg := theme.Paper2, theme.Ink2
							if active {
								bg, fg = accent.Container, accent.OnContainer
							}
							ui.Box().Key("npk-" + dm.ID).Style(
								style.Padding(4, 10), style.Radius(8), style.Background(bg),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(dm.Name).Children(func() {
								ui.Text(dm.Name).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg))
							}).OnClick(func() {
								s.console.newProjKind = dm.ID
								s.invalidate()
							})
						}
						ui.Spacer()
						btnEl(s.tr("取消", "Cancel"), btnPlain, true).OnClick(func() {
							s.console.newProjOpen = false
							s.invalidate()
						})
						s.consolePrimaryBtn("np-create", s.tr("创建", "Create"), func() {
							title := strings.TrimSpace(s.console.newProjName)
							if title == "" || s.mem == nil {
								return
							}
							id := fmt.Sprintf("proj-%d", time.Now().Unix()%100000)
							meta, err := s.mem.CreateProjectSpace(id, title, s.console.newProjKind, strings.TrimSpace(s.console.newProjDesc))
							if err == nil {
								s.setStr("console:newproj:name", &s.console.newProjName, "")
								s.setStr("console:newproj:desc", &s.console.newProjDesc, "")
								s.console.newProjOpen = false
								s.console.activeProjectID = meta.ID
								s.console.projectDetailTab = "business"
								s.consoleSwitchView(cViewProjectDetail)
							}
						})
					})
				})
			}

			if len(projects) == 0 {
				s.consoleCard("c-proj-empty", func() {
					ui.Text(s.tr("当前本地工作区还没有项目", "No projects in workspace yet")).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(theme.Ink))
					ui.Text(s.tr("点击右上角「+ 新建项目」创建首个项目，或在主聊天中让 Agent 自动沉淀项目空间。", "Click '+ New Project' to create your first project space.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
				})
				return
			}

			// 2-column Quiet M3E Project Grid
			for i := 0; i < len(projects); i += 2 {
				ui.Row().Key(fmt.Sprintf("prow-%d", i)).Style(style.Gap(14), style.Width(style.Fill)).Children(func() {
					for j := i; j < min(i+2, len(projects)); j++ {
						p := projects[j]
						dm := findConsoleDomain(p.Kind)
						seed := theme.Seed(dm.Seed)
						ui.Column().Key("pcard-" + p.ID).Style(
							style.Grow(1), style.MinWidth(0), style.Padding(16, 18), style.Radius(16), style.Gap(10),
							style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
							style.Hover(style.Background(theme.Paper2.Alpha(0.45))), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(p.Title).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
								ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
									// Quiet M3E micro-dot domain badge (NO rainbow blob wash!)
									ui.Row().Style(style.Padding(3, 9), style.Radius(8), style.Gap(6), style.Align(style.Center), style.Background(theme.Paper2)).Children(func() {
										ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(seed.Primary))
										ui.Text(dm.Badge).Style(style.FontSize(11), style.FontWeight(650), style.TextColor(theme.Ink2))
									})
								})
								ui.Spacer()
								ui.Text(fmt.Sprintf(s.tr("%d 个源文件", "%d files"), p.SourceCount)).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
							})
							ui.Text(p.Title).Style(style.FontSize(15), style.FontWeight(700), style.TextColor(theme.Ink), style.SingleLine(true))
							desc := p.Description
							if strings.TrimSpace(desc) == "" {
								desc = dm.Summary
							}
							ui.Text(desc).Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink2))
							ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
							ui.Row().Style(style.Align(style.Center), style.Padding(4, 0, 0, 0)).Children(func() {
								ui.Text(s.tr("更新于 ", "Updated ") + p.UpdatedAt.Format("01-02 15:04")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
								ui.Spacer()
								ui.Text(s.tr("进入项目 →", "Open →")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary))
							})
						}).OnClick(func() {
							s.console.activeProjectID = p.ID
							s.console.projectDetailTab = "business"
							s.consoleSwitchView(cViewProjectDetail)
						})
					}
					if i+1 == len(projects) {
						ui.Box().Style(style.Grow(1))
					}
				})
			}
		},
	)
}

func (s *Shell) consoleProjectDetailView() {
	accent := s.consoleAccent()
	var p memory.ProjectMeta
	if s.mem != nil && s.console.activeProjectID != "" {
		if m, err := s.mem.GetProject(s.console.activeProjectID); err == nil {
			p = m
		}
	}
	if p.ID == "" {
		s.consoleSwitchView(cViewProjects)
		return
	}
	dm := findConsoleDomain(p.Kind)

	s.consolePage("c-proj-detail", p.Title,
		fmt.Sprintf("%s · Slot project.businessPanel ← module:%s", dm.Name, dm.ID),
		func() {
			btnEl(s.tr("← 返回项目列表", "← Projects"), btnPlain, true).OnClick(func() {
				s.consoleSwitchView(cViewProjects)
			})
			s.consolePrimaryBtn("pd-wb", s.tr("在工作台打开", "Open in Workbench"), func() {
				rec := s.StartWorkbenchSession(p.Title)
				_ = s.MountProject(rec.ID, p.ID)
			})
		},
		func() {
			// Segmented Detail Tabs
			ui.Row().Style(style.Padding(3), style.Gap(3), style.Radius(11), style.Background(theme.Paper2), style.Align(style.Center)).Children(func() {
				tab := func(id, lbl string) {
					active := s.console.projectDetailTab == id
					bg, fg := style.Transparent, theme.Ink2
					if active {
						bg, fg = theme.Elevated, accent.Primary
					}
					ui.Box().Key("pdtab-" + id).Style(
						style.Padding(6, 14), style.Radius(8), style.Background(bg),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(lbl).Children(func() {
						ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(fg))
					}).OnClick(func() {
						s.console.projectDetailTab = id
						s.invalidate()
					})
				}
				tab("business", s.tr("业务面板", "Business Slot"))
				tab("files", s.tr("项目文件", "Files"))
				tab("rules", s.tr("规则与概览", "Rules & Overview"))
			})

			switch s.console.projectDetailTab {
			case "files":
				s.consoleCard("pd-files", func() {
					ui.Text(s.tr("项目源文件（通用底座层）", "Project Sources (Universal Base)")).Style(style.FontSize(13.5), style.FontWeight(700), style.TextColor(theme.Ink))
					sources, _ := s.mem.LoadProjectSources(p.ID)
					if len(sources) == 0 {
						ui.Text(s.tr("当前项目暂无挂载源文件，可在「文件」空间或对话中归档资料到此项目。", "No source files attached yet.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
					} else {
						for name, content := range sources {
							name := name
							ui.Row().Key("pds-" + name).Style(
								style.Padding(9, 12), style.Radius(10), style.Background(theme.Paper2),
								style.Align(style.Center),
							).Children(func() {
								ui.Text(name).Style(style.Font(mono), style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
								ui.Spacer()
								ui.Text(fmt.Sprintf("%d chars", len(content))).Style(style.FontSize(11), style.TextColor(theme.Ink3))
							})
						}
					}
				})
			case "rules":
				s.consoleCard("pd-rules", func() {
					ui.Text(s.tr("项目记忆规则（RULES.md）", "Project Rules (RULES.md)")).Style(style.FontSize(13.5), style.FontWeight(700), style.TextColor(theme.Ink))
					rules := strings.TrimSpace(s.mem.ReadProjectRules(p.ID))
					if rules == "" {
						rules = s.tr("尚未配置专属项目规则；默认遵循团队通用底座记忆策略。", "No custom project rules configured yet.")
					}
					ui.Box().Style(style.Padding(12), style.Radius(10), style.Background(theme.Paper2)).Children(func() {
						ui.Text(rules).Style(style.Font(mono), style.FontSize(12), style.LineHeight(1.6), style.TextColor(theme.Ink2))
					})
				})
			default:
				// Developer-Owned Business Panel Extension Slot (project.businessPanel)
				s.consoleRenderBusinessSlot(p, dm)
			}
		},
	)
}

func (s *Shell) consoleRenderBusinessSlot(p memory.ProjectMeta, dm consoleDomainModule) {
	// Count live todos linked to this project
	openTodos, doneTodos := 0, 0
	if s.data != nil && s.data.Todos != nil {
		for _, td := range s.data.Todos.List(apps.FilterAll) {
			if td.ProjectID == p.ID {
				if td.Done {
					doneTodos++
				} else {
					openTodos++
				}
			}
		}
	}

	s.consoleCard("pd-biz-slot", func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(fmt.Sprintf("%s · %s", dm.Name, s.tr("开发者扩展业务槽", "Business Panel Slot"))).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(theme.Ink))
			ui.Spacer()
			ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(theme.Paper2)).Children(func() {
				ui.Text("project.businessPanel:" + dm.ID).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3))
			})
		})

		// KPI strip (Quiet M3E tonal tiles — NO loud colors!)
		ui.Row().Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
			kpi := func(k, lbl, val, meta string) {
				ui.Column().Key(k).Style(style.Grow(1), style.Padding(12, 14), style.Radius(12), style.Background(theme.Paper2), style.Gap(3)).Children(func() {
					ui.Text(lbl).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					ui.Text(val).Style(style.Font(theme.Display), style.FontSize(22), style.FontWeight(800), style.TextColor(theme.Ink))
					ui.Text(meta).Style(style.FontSize(11), style.TextColor(theme.Ink2))
				})
			}
			kpi("k1", s.tr("关联资料", "Sources"), fmt.Sprint(p.SourceCount), s.tr("已建立语义索引", "Indexed"))
			kpi("k2", s.tr("知识页", "Wiki Pages"), fmt.Sprint(p.WikiPages), s.tr("自动沉淀概览", "Auto-compiled"))
			kpi("k3", s.tr("待办事项", "Open Todos"), fmt.Sprint(openTodos), fmt.Sprintf(s.tr("已完成 %d 项", "%d done"), doneTodos))
			kpi("k4", s.tr("外部挂载", "Mounts"), fmt.Sprint(p.ExternalMounts), s.tr("只读目录映射", "Read-only"))
		})

		ui.Text(dm.Summary).Style(style.FontSize(12.5), style.LineHeight(1.6), style.TextColor(theme.Ink2))
	})
}

// ==================== VIEW: UNIVERSAL FILE SPACE (SEPARATE FROM ARTIFACTS) ====================

func (s *Shell) consoleFilesView() {
	accent := s.consoleAccent()
	var activeBiz *consoleBusinessFolder
	for i := range consoleBusinessFolders {
		if consoleBusinessFolders[i].ID == s.console.fileSpaceFolder {
			activeBiz = &consoleBusinessFolders[i]
			break
		}
	}

	s.consolePage("c-files", s.tr("文件空间", "File Space"),
		s.tr("团队与个人资料管理中心（与「资源库」产物解耦）；按开发者注册的业务目录自动提供上传与 Agent 调用指引。", "Universal file management (distinct from Artifacts) with developer-owned files.businessFolders guides."),
		func() {
			// Team / Personal segmented switcher
			ui.Row().Style(style.Padding(3), style.Gap(3), style.Radius(10), style.Background(theme.Paper2)).Children(func() {
				seg := func(id, lbl string) {
					active := s.console.fileSpaceScope == id
					bg, fg := style.Transparent, theme.Ink2
					if active {
						bg, fg = theme.Elevated, accent.Primary
					}
					ui.Box().Key("fs-sc-" + id).Style(style.Padding(5, 12), style.Radius(8), style.Background(bg), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(lbl).Children(func() {
						ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(fg))
					}).OnClick(func() {
						s.console.fileSpaceScope = id
						s.invalidate()
					})
				}
				seg("team", s.tr("团队空间", "Team Space"))
				seg("personal", s.tr("个人空间", "Personal"))
			})
		},
		func() {
			ui.Row().Style(style.Gap(16), style.Width(style.Fill), style.Align(style.Start)).Children(func() {
				// Left Directory Tree (Universal Base + files.businessFolders slot)
				ui.Column().Key("fs-side").Style(
					style.Width(240), style.Padding(12), style.Radius(16), style.Gap(4),
					style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.NoShrink(true),
				).Children(func() {
					ui.Text(s.tr("通用底座目录", "Base Folders")).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(theme.Ink3), style.Padding(2, 6, 4, 6))
					folderBtn := func(id, label string) {
						active := s.console.fileSpaceFolder == id
						bg, fg := style.Transparent, theme.Ink2
						if active {
							bg, fg = accent.Container, accent.OnContainer
						}
						ui.Row().Key("fsf-" + id).Style(
							style.Padding(7, 9), style.Radius(9), style.Gap(8), style.Align(style.Center),
							style.Background(bg), style.Hover(style.Background(func() style.Color {
								if active {
									return bg
								}
								return theme.Paper2
							}())), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(label).Children(func() {
							ui.Icon(lucide.Folder()).Style(style.FontSize(13), style.TextColor(fg), style.NoShrink(true))
							ui.Text(label).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
						}).OnClick(func() {
							s.console.fileSpaceFolder = id
							s.invalidate()
						})
					}
					folderBtn("all", s.tr("全部文件", "All Files"))
					folderBtn("base-common", s.tr("通用资料目录", "General Docs"))

					ui.Box().Style(style.Height(1), style.Margin(6, 4), style.Background(theme.Line))
					ui.Text(s.tr("业务指引目录 · Slot", "Business Folders · Slot")).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(theme.Ink3), style.Padding(2, 6, 4, 6))
					for _, bf := range consoleBusinessFolders {
						folderBtn(bf.ID, bf.Name)
					}
				})

				// Right Content: Clean Dual-Guide Card (ZERO thick border-left!) + Live Workspace Files
				ui.Column().Key("fs-main").Style(style.Grow(1), style.MinWidth(0), style.Gap(14)).Children(func() {
					s.consoleCard("fs-guide", func() {
						if activeBiz != nil {
							dm := findConsoleDomain(activeBiz.DomainID)
							ui.Row().Style(style.Align(style.Center)).Children(func() {
								ui.Text(activeBiz.Name).Style(style.FontSize(15), style.FontWeight(700), style.TextColor(theme.Ink))
								ui.Spacer()
								ui.Box().Style(style.Padding(3, 9), style.Radius(8), style.Background(accent.Container)).Children(func() {
									ui.Text(dm.Name + s.tr(" · 业务指引", " · Guide")).Style(style.FontSize(11), style.FontWeight(650), style.TextColor(accent.OnContainer))
								})
							})
							ui.Row().Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
								guideBox := func(k, hd, body string) {
									ui.Column().Key(k).Style(style.Grow(1), style.Padding(12, 14), style.Radius(12), style.Background(theme.Paper2), style.Gap(4)).Children(func() {
										ui.Text(hd).Style(style.FontSize(12), style.FontWeight(700), style.TextColor(theme.Ink))
										ui.Text(body).Style(style.FontSize(12), style.LineHeight(1.55), style.TextColor(theme.Ink2))
									})
								}
								guideBox("gb-h", s.tr("给人看的上传指引", "Human Upload Guide"), activeBiz.UploadGuide)
								guideBox("gb-a", s.tr("给 Agent 看的调用约束", "Agent Retrieval Policy"), activeBiz.AgentGuide)
							})
						} else {
							ui.Row().Style(style.Align(style.Center)).Children(func() {
								ui.Text(s.tr("工作区文件索引", "Workspace File Index")).Style(style.FontSize(15), style.FontWeight(700), style.TextColor(theme.Ink))
								ui.Spacer()
								if s.mem != nil {
									btnEl(s.tr("在 Finder 中打开", "Reveal in Finder"), btnPlain, true).OnClick(func() {
										if runtime.GOOS == "darwin" {
											_ = exec.Command("open", s.mem.Root()).Start()
										}
									})
								}
							})
							ui.Text(s.tr("实时映射本地 Agent 工作区资料，支持语义检索与精准引用；Agent 产出的交付成果请前往顶部「更多 ⌄ → 资源库」查看。", "Live workspace files indexed for Agent retrieval; deliverables live separately in More → Artifacts.")).Style(style.FontSize(12.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
						}
					})

					// Live File List
					entries := s.listWorkspaceFiles(40)
					s.consoleCard("fs-list", func() {
						ui.Text(fmt.Sprintf(s.tr("文件列表（%d）", "Files (%d)"), len(entries))).Style(style.FontSize(13), style.FontWeight(700), style.TextColor(theme.Ink))
						if len(entries) == 0 {
							ui.Text(s.tr("当前目录暂无文件", "No files yet")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
							return
						}
						for _, ef := range entries {
							ef := ef
							ui.Row().Key("fsrow-" + ef.rel).Style(
								style.Padding(9, 10), style.Radius(10), style.Gap(10), style.Align(style.Center),
								style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(ef.rel).Children(func() {
								ext := strings.ToUpper(strings.TrimPrefix(filepath.Ext(ef.rel), "."))
								if ext == "" {
									ext = "TXT"
								}
								ui.Box().Style(style.Width(34), style.Height(30), style.Radius(8), style.Background(theme.Paper2), style.NoShrink(true)).Children(func() {
									ui.Text(ext).Style(style.FontSize(9.5), style.FontWeight(700), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
								})
								ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
									ui.Text(ef.rel).Style(style.Font(mono), style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
									ui.Text(fmt.Sprintf("%s · %s", ef.sizeStr, ef.mod.Format("01-02 15:04"))).Style(style.FontSize(11), style.TextColor(theme.Ink3))
								})
								ui.Text(s.tr("预览", "Preview")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary))
							}).OnClick(func() {
								s.console.selectedFilePath = ef.abs
								raw, _ := os.ReadFile(ef.abs)
								txt := string(raw)
								if len(txt) > 1600 {
									txt = txt[:1600] + "\n…"
								}
								s.console.filePreviewBody = txt
								s.invalidate()
							})
						}
					})

					if s.console.selectedFilePath != "" {
						s.consoleCard("fs-prev", func() {
							ui.Row().Style(style.Align(style.Center)).Children(func() {
								ui.Text(filepath.Base(s.console.selectedFilePath)).Style(style.FontSize(13), style.FontWeight(700), style.TextColor(theme.Ink))
								ui.Spacer()
								btnEl(s.tr("关闭预览", "Close"), btnPlain, true).OnClick(func() {
									s.console.selectedFilePath = ""
									s.invalidate()
								})
							})
							ui.Box().Style(style.Padding(12), style.Radius(10), style.Background(theme.Paper2)).Children(func() {
								ui.Text(s.console.filePreviewBody).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
							})
						})
					}
				})
			})
		},
	)
}

// ==================== VIEW: INBOX & TODOS (待办) ====================

func (s *Shell) consoleInboxView() {
	todoSig := s.strSig("console:newtodo", &s.console.newTodoDraft)
	var inboxItems []apps.InboxItem
	if s.data != nil && s.data.Inbox != nil {
		inboxItems = s.data.Inbox.List("", "")
	}
	var todos []apps.Todo
	if s.data != nil && s.data.Todos != nil {
		todos = s.data.Todos.List(apps.FilterAll)
	}

	s.consolePage("c-inbox", s.tr("待办与协同收件箱", "Inbox & Todos"),
		s.tr("集中处理 Agent 待确认动作、A2A 跨人协作请求与个人待办。", "Action approvals, A2A collaboration requests, and personal todos in one calm queue."),
		nil,
		func() {
			// Quick Add Todo Bar
			ui.Row().Key("c-add-todo").Style(
				style.Padding(8, 12), style.Radius(14), style.Gap(10), style.Align(style.Center),
				style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.TextInput(todoSig).Placeholder(s.tr("+ 快速添加一条待办事项，回车保存…", "+ Add a todo item…")).Style(
					style.Grow(1), style.MinWidth(0), style.FontSize(13),
					style.Background(style.Transparent), style.BorderWidth(0), style.Padding(4, 0),
				)
				s.consolePrimaryBtn("td-add", s.tr("添加待办", "Add Todo"), func() {
					txt := strings.TrimSpace(s.console.newTodoDraft)
					if txt == "" || s.data == nil || s.data.Todos == nil {
						return
					}
					_, _, _ = s.data.Todos.Add(apps.NewTodo{Title: txt})
					s.setStr("console:newtodo", &s.console.newTodoDraft, "")
					s.invalidate()
				})
			})

			// A2A / Approval Inbox Section
			s.consoleCard("ibx-sec", func() {
				ui.Text(fmt.Sprintf(s.tr("协同收件箱（%d）", "Collaboration Inbox (%d)"), len(inboxItems))).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(theme.Ink))
				if len(inboxItems) == 0 {
					ui.Text(s.tr("当前没有待处理的跨人协作或审批事项。", "No pending A2A or approval items.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
				} else {
					for _, it := range inboxItems {
						it := it
						ui.Row().Key("ibxi-" + it.ID).Style(
							style.Padding(10, 12), style.Radius(12), style.Gap(12), style.Align(style.Center),
							style.Background(theme.Paper2),
						).Children(func() {
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
								ui.Text(it.Title).Style(style.FontSize(13), style.FontWeight(650), style.TextColor(theme.Ink))
								if it.Body != "" {
									ui.Text(it.Body).Style(style.FontSize(12), style.TextColor(theme.Ink2))
								}
							})
							if it.Status == apps.InboxDone {
								ui.Text(s.tr("✓ 已处理", "✓ Done")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.OkFg))
							} else {
								s.consolePrimaryBtn("ibx-res-"+it.ID, s.tr("确认处理", "Resolve"), func() {
									_, _ = s.data.Inbox.SetStatus(it.ID, apps.InboxDone, "Resolved in Console")
									s.invalidate()
								})
							}
						})
					}
				}
			})

			// Todos Section
			s.consoleCard("todos-sec", func() {
				ui.Text(fmt.Sprintf(s.tr("个人待办清单（%d）", "Todo List (%d)"), len(todos))).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(theme.Ink))
				if len(todos) == 0 {
					ui.Text(s.tr("暂无待办，可在上方输入框快速创建。", "No todos yet.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
				} else {
					for _, td := range todos {
						td := td
						ui.Row().Key("ctd-" + td.ID).Style(
							style.Padding(9, 12), style.Radius(11), style.Gap(10), style.Align(style.Center),
							style.Background(theme.Paper2), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(td.Title).Children(func() {
							chkBg := theme.Elevated
							if td.Done {
								chkBg = s.consoleAccent().Primary
							}
							ui.Box().Style(style.Width(18), style.Height(18), style.Radius(6), style.Background(chkBg), style.BorderWidth(1), style.BorderColor(theme.Line), style.NoShrink(true)).Children(func() {
								if td.Done {
									ui.Icon(iconCheck).Style(style.FontSize(11), style.TextColor(theme.PureWhite), style.Margin(style.AutoMargin))
								}
							})
							fg := theme.Ink
							if td.Done {
								fg = theme.Ink3
							}
							ui.Text(td.Title).Style(style.FontSize(13), style.TextColor(fg), style.Grow(1))
							if lbl := td.DueLabel(s.data.Now()); lbl != "" {
								ui.Text(lbl).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
							}
						}).OnClick(func() {
							_, _, _ = s.data.Todos.SetDone([]string{td.ID}, !td.Done)
							s.invalidate()
						})
					}
				}
			})
		},
	)
}

// ==================== HUB VIEWS: IDEAS / TASKS / CALENDAR / SKILLS / ARTIFACTS / SETTINGS ====================

func (s *Shell) consoleIdeasView() {
	var ideas []apps.Idea
	if s.data != nil && s.data.Ideas != nil {
		ideas = s.data.Ideas.List("")
	}
	s.consolePage("c-ideas", s.tr("点子", "Ideas"),
		s.tr("Agent 后台主动扫描工作区生成的行动建议，一键转为对话执行。", "Proactive workspace ideas ready to execute in 1 click."),
		nil,
		func() {
			if len(ideas) == 0 {
				s.consoleCard("c-ideas-empty", func() {
					ui.Text(s.tr("暂无新点子建议", "No active ideas right now")).Style(style.FontSize(13), style.TextColor(theme.Ink2))
				})
				return
			}
			for _, id := range ideas {
				id := id
				s.consoleCard("cid-"+id.ID, func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
							ui.Text(id.Title).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(theme.Ink))
							ui.Text(id.Rationale).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
						})
						s.consolePrimaryBtn("idea-run-"+id.ID, s.tr("交给 Agent 执行", "Run Idea"), func() {
							s.switchSession(mainSessionID)
							s.consoleSwitchView(cViewChat)
							prompt := id.SuggestedPrompt
							if prompt == "" {
								prompt = id.Title
							}
							s.send(prompt, "console-idea")
						})
					})
				})
			}
		},
	)
}

func (s *Shell) consoleTasksView() {
	s.consolePage("c-tasks", s.tr("任务与周期任务", "Tasks & Schedules"),
		s.tr("管理自动触发的定时任务与后台执行队列。", "Scheduled automations and background execution tasks."),
		nil,
		func() {
			var scheds []apps.ScheduledTask
			if s.data != nil && s.data.Schedules != nil {
				scheds = s.data.Schedules.List(true)
			}
			s.consoleCard("c-sched-card", func() {
				ui.Text(fmt.Sprintf(s.tr("周期任务（%d）", "Scheduled Tasks (%d)"), len(scheds))).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(theme.Ink))
				if len(scheds) == 0 {
					ui.Text(s.tr("暂无周期任务", "No scheduled tasks")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
					return
				}
				for _, sc := range scheds {
					ui.Row().Key("csc-" + sc.ID).Style(style.Padding(9, 12), style.Radius(10), style.Background(theme.Paper2), style.Align(style.Center)).Children(func() {
						ui.Column().Style(style.Gap(2), style.Grow(1), style.MinWidth(0)).Children(func() {
							ui.Text(sc.Title).Style(style.FontSize(13), style.FontWeight(650), style.TextColor(theme.Ink))
							spec := sc.CronExpr
							if spec == "" {
								spec = string(sc.Kind)
							}
							ui.Text(spec).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
						})
						lbl := s.tr("运行中", "Active")
						if !sc.Enabled || sc.Paused {
							lbl = s.tr("已暂停", "Paused")
						}
						ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
					})
				}
			})
		},
	)
}

func (s *Shell) consoleCalendarView() {
	var events []apps.CalendarEvent
	if s.data != nil && s.data.Calendar != nil {
		events = s.data.Calendar.List()
	}
	s.consolePage("c-cal", s.tr("日程", "Calendar"),
		s.tr("查看项目里程碑、专注时段与会议安排。", "Milestones, focus blocks, and meetings."),
		nil,
		func() {
			s.consoleCard("c-cal-list", func() {
				if len(events) == 0 {
					ui.Text(s.tr("近期暂无日程安排，可在主聊天中直接说「帮我约明天下午 3 点产品评审」。", "No upcoming calendar events yet.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
					return
				}
				for _, ev := range events {
					ui.Row().Key("cev-" + ev.ID).Style(style.Padding(10, 12), style.Radius(10), style.Background(theme.Paper2), style.Align(style.Center)).Children(func() {
						ui.Column().Style(style.Gap(2), style.Grow(1), style.MinWidth(0)).Children(func() {
							ui.Text(ev.Title).Style(style.FontSize(13), style.FontWeight(650), style.TextColor(theme.Ink))
							ui.Text(ev.StartAt.Format("01-02 15:04") + " – " + ev.EndAt.Format("15:04")).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3))
						})
						if ev.Category != "" {
							ui.Text(ev.Category).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
						}
					})
				}
			})
		},
	)
}

func (s *Shell) consoleSkillsView() {
	s.consolePage("c-skills", s.tr("技能库", "Skills"),
		s.tr("控制 pi-go 可加载的能力技能，按需启停。", "Manage skills available to your pi-go agent."),
		nil,
		func() {
			if s.skStore == nil {
				return
			}
			skills, _ := s.skStore.List()
			disabled := map[string]bool{}
			for _, id := range s.settings.get().DisabledSkills {
				disabled[id] = true
			}
			s.consoleCard("c-sk-list", func() {
				if len(skills) == 0 {
					ui.Text(s.tr("暂无已安装技能", "No installed skills")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
					return
				}
				for _, sk := range skills {
					sk := sk
					on := !disabled[sk.ID]
					ui.Row().Key("csk-" + sk.ID).Style(style.Padding(10, 12), style.Radius(11), style.Background(theme.Paper2), style.Align(style.Center), style.Gap(12)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(sk.Name).Style(style.FontSize(13), style.FontWeight(650), style.TextColor(theme.Ink))
							if sk.Description != "" {
								ui.Text(sk.Description).Style(style.FontSize(12), style.TextColor(theme.Ink2))
							}
						})
						lbl := s.tr("已启用", "Enabled")
						bg, fg := theme.OkBg, theme.OkFg
						if !on {
							lbl = s.tr("已停用", "Disabled")
							bg, fg = theme.Paper3, theme.Ink3
						}
						ui.Box().Style(style.Padding(4, 10), style.Radius(999), style.Background(bg), style.Cursor(style.CursorPointer), style.NoShrink(true)).Role(ui.RoleButton).Label(sk.Name).Children(func() {
							ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(650), style.TextColor(fg))
						}).OnClick(func() {
							s.toggleSkillEnabled(sk.ID)
						})
					})
				}
			})
		},
	)
}

func (s *Shell) consoleResourcesView() {
	var cards []apps.CardArtifact
	var files []apps.FileArtifact
	if s.data != nil && s.data.Artifacts != nil {
		cards = s.data.Artifacts.ListCards("", "")
		if s.mem != nil {
			files = s.data.Artifacts.ListFiles(s.mem.Root(), "", "")
		}
	}
	s.consolePage("c-resources", s.tr("资源库（Artifacts）", "Artifacts"),
		s.tr("Agent 生成的结构化卡片与正式交付产物；原始素材与资料库请前往顶部「文件」。", "Agent deliverables and interactive cards, kept strictly separate from File Space."),
		func() {
			btnEl(s.tr("前往文件空间 →", "Open File Space →"), btnPlain, true).OnClick(func() {
				s.consoleSwitchView(cViewFiles)
			})
		},
		func() {
			s.consoleCard("c-art-cards", func() {
				ui.Text(fmt.Sprintf(s.tr("交互产物卡片（%d）· 交付文件（%d）", "Cards (%d) · Deliverable Files (%d)"), len(cards), len(files))).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(theme.Ink))
				if len(cards) == 0 && len(files) == 0 {
					ui.Text(s.tr("暂无沉淀的产物，对话中生成的交付文档与卡片会自动汇总到这里。", "No artifacts recorded yet.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
				}
				for _, c := range cards {
					ui.Row().Key("cac-" + c.ID).Style(style.Padding(9, 12), style.Radius(10), style.Background(theme.Paper2), style.Align(style.Center)).Children(func() {
						ui.Text(c.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
						ui.Text(c.UpdatedAt.Format("01-02 15:04")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					})
				}
				for _, f := range files {
					ui.Row().Key("caf-" + f.ID).Style(style.Padding(9, 12), style.Radius(10), style.Background(theme.Paper2), style.Align(style.Center)).Children(func() {
						ui.Text(f.Name).Style(style.Font(mono), style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
						ui.Text(f.Source).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					})
				}
			})
		},
	)
}

func (s *Shell) consoleSettingsView() {
	accent := s.consoleAccent()
	st := s.settings.get()

	s.consolePage("c-settings", s.tr("设置与扩展边界", "Settings & Architecture"),
		s.tr("统一配置 Agent Lite 轻浮窗与控制台的外观、模型策略，以及开发者预留的业务扩展槽。", "Configure skins, default launch mode, pi-go model, and inspect developer extension slots."),
		nil,
		func() {
			// Appearance & Default Mode Card
			s.consoleCard("c-set-ui", func() {
				ui.Text(s.tr("外观与启动形态", "Appearance & Launch Mode")).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(theme.Ink))

				// Skin row
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					ui.Text(s.tr("视觉皮肤（Quiet M3E）", "Theme Skin")).Style(style.FontSize(13), style.TextColor(theme.Ink2))
					ui.Spacer()
					ui.Row().Style(style.Gap(6)).Children(func() {
						for _, sk := range []struct{ id, lbl string }{
							{theme.SkinPaper, s.tr("纸面", "Paper")},
							{theme.SkinDark, s.tr("深墨", "Dark")},
							{theme.SkinGlass, s.tr("磨砂", "Glass")},
						} {
							sk := sk
							active := theme.Skin() == sk.id
							bg, fg := theme.Paper2, theme.Ink2
							if active {
								bg, fg = accent.Container, accent.OnContainer
							}
							ui.Box().Key("set-sk-" + sk.id).Style(style.Padding(5, 12), style.Radius(9), style.Background(bg), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(sk.lbl).Children(func() {
								ui.Text(sk.lbl).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(fg))
							}).OnClick(func() {
								theme.SetSkin(sk.id)
								s.settings.update(func(x *Settings) { x.Theme = sk.id })
								s.themeSig().Set(theme.Pieces())
								s.invalidate()
							})
						}
					})
				})

				// Default Launch Mode row (Lite / Panel / Console)
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					ui.Text(s.tr("默认呼出形态", "Default Mode")).Style(style.FontSize(13), style.TextColor(theme.Ink2))
					ui.Spacer()
					ui.Row().Style(style.Gap(6)).Children(func() {
						for _, md := range []struct{ id, lbl string }{
							{ModeLite, s.tr("轻浮窗 (Lite)", "Lite")},
							{ModePanel, s.tr("侧边对话卡", "Panel")},
							{ModeConsole, s.tr("桌面控制台", "Console")},
						} {
							md := md
							active := st.Mode == md.id
							bg, fg := theme.Paper2, theme.Ink2
							if active {
								bg, fg = accent.Container, accent.OnContainer
							}
							ui.Box().Key("set-md-" + md.id).Style(style.Padding(5, 12), style.Radius(9), style.Background(bg), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(md.lbl).Children(func() {
								ui.Text(md.lbl).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(fg))
							}).OnClick(func() {
								s.settings.update(func(x *Settings) { x.Mode = md.id })
								s.invalidate()
							})
						}
					})
				})
			})

			// Developer-Owned Business Extension Slot Registry
			s.consoleCard("c-set-slots", func() {
				ui.Text(s.tr("开发者业务扩展边界注册表（domain.registry）", "Business Extension Slot Registry")).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(theme.Ink))
				for _, sl := range []struct{ id, desc string }{
					{"project.businessPanel", s.tr("项目详情业务面板槽（产品研发 / 客户交付 / 增长与内容 / 通用底座）", "Domain-specific Project Detail panel")},
					{"files.businessFolders", s.tr("文件空间业务指引目录槽（给人看的上传指引 + 给 Agent 看的调用约束）", "Guided folders in File Space")},
					{"workbench.artifactViewer", s.tr("工作台右侧分屏产物与 Diff 预览槽", "Workbench right split-pane viewer")},
					{"chat.actionCard", s.tr("高风险动作确认卡槽（串联 pi-go Confirm 审批门）", "High-risk action confirmation gate")},
				} {
					ui.Row().Key("sl-" + sl.id).Style(style.Padding(9, 12), style.Radius(10), style.Background(theme.Paper2), style.Align(style.Center), style.Gap(12)).Children(func() {
						ui.Text(sl.id).Style(style.Font(mono), style.FontSize(12), style.FontWeight(650), style.TextColor(accent.Primary))
						ui.Text(sl.desc).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Grow(1))
					})
				}
			})
		},
	)
}
