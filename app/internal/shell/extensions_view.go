package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/theme"
)

// ==================== UNIFIED EXTENSIONS HUB (QODER-STYLE) ====================
//
// Consolidates every extensibility mechanism into one predictable left-nav Hub:
//   - Plugins    : Open Agent Plugin standard bundles (skills + hooks + MCP)
//   - Skills     : Reusable workflow skills
//   - Connectors : External integrations + MCP servers (merged cleanly)
//   - Hooks      : Local lifecycle shell hooks
//   - Agent      : Built-in & delegated agent profiles
//   - IM         : Messaging channels (placeholder — coming soon)
//   - App        : Built-in & custom Agent Lite mini-apps
//   - Modules    : Hidden developer Harness modules (projects layout + dedicated pages)

type extensionsUIState struct {
	tab            string // "plugins" | "skills" | "connectors" | "hooks" | "agent" | "im" | "apps" | "modules"
	showModulesNav bool   // hidden developer unlock inside Extensions
}

var (
	extUIMu sync.Mutex
	extUIs  = map[*Shell]*extensionsUIState{}
)

func extUI(s *Shell) *extensionsUIState {
	extUIMu.Lock()
	st, ok := extUIs[s]
	extUIMu.Unlock()
	if ok {
		return st
	}
	extUIMu.Lock()
	defer extUIMu.Unlock()
	if st, ok = extUIs[s]; ok {
		return st
	}
	st = &extensionsUIState{tab: "plugins"}
	extUIs[s] = st
	return st
}

func (s *Shell) openExtensionsTab(tab string) {
	st := extUI(s)
	if tab != "" {
		st.tab = tab
	}
	s.consoleSwitchView(cViewExtensions)
}

func (s *Shell) consoleExtensionsView() {
	st := extUI(s)
	if st.tab == "" {
		st.tab = "plugins"
	}

	// Counts for Qoder-style right-aligned numbers in the left sidebar
	skillCount := 0
	if s.skStore != nil {
		if list, err := s.skStore.List(); err == nil {
			skillCount = len(list)
		}
	}
	connCount := 0
	if s.mcpStore != nil {
		if list, err := s.mcpStore.List(); err == nil {
			connCount = len(list)
		}
	}
	hookCount := 0
	if cfg, err := s.loadHooksConfig(); err == nil {
		hookCount = len(cfg.Hooks)
	}
	appCount := 0
	if s.plugins != nil {
		appCount = len(s.plugins.All())
	}
	pluginBundles := s.scanStandardAgentPlugins()
	modReg := s.moduleRegistry()
	mods := modReg.All()
	devMode := s.settings != nil && s.settings.get().DeveloperMode
	showModules := devMode || st.showModulesNav || len(mods) > 0

	ui.Row().Key("c-ext-split").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLowest)).Children(func() {
		// Left sidebar (Qoder Extensions style)
		ui.Column().Key("c-ext-nav").Style(
			style.Width(216), style.Height(style.Fill), style.Padding(20, 12, 16, 12), style.Gap(4),
			style.Background(theme.SurfaceLow), style.NoShrink(true),
		).Children(func() {
			ui.Text(s.tr("扩展", "Extensions")).Style(
				style.Font(theme.Display), style.FontSize(18), style.FontWeight(600),
				style.TextColor(theme.Ink), style.Padding(0, 10, 10, 10),
			)

			navRow := func(id, lbl string, ico *ui.SVG, count string) {
				active := st.tab == id
				bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
				if active {
					bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
				}
				ui.Row().Key("exttab-"+id).Style(
					style.Height(36), style.Padding(0, 11), style.Radius(999), style.Gap(9), style.Align(style.Center),
					style.Background(bg), style.Hover(style.Background(func() style.Color {
						if active {
							return bg
						}
						return theme.SurfaceHigh
					}())),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Icon(ico).Style(style.FontSize(14.5), style.TextColor(fg), style.NoShrink(true))
					ui.Text(lbl).Style(style.FontSize(13), style.FontWeight(fw), style.TextColor(fg), style.Grow(1), style.SingleLine(true))
					if count != "" {
						ui.Text(count).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.NoShrink(true))
					}
				}).OnClick(func() {
					st.tab = id
					s.invalidate()
				})
			}

			subProfiles := s.subagentProfiles()
			navRow("plugins", "Plugins", lucide.Puzzle(), fmt.Sprint(len(pluginBundles)))
			navRow("skills", "Skills", lucide.Sparkles(), fmt.Sprint(skillCount))
			navRow("connectors", "Connectors", lucide.Plug(), fmt.Sprint(connCount))
			navRow("im", "IM", lucide.MessageCircle(), "0")
			navRow("agent", "Agent", lucide.Bot(), fmt.Sprint(4+len(subProfiles)))
			navRow("hooks", "Hooks", lucide.Zap(), fmt.Sprint(hookCount))
			navRow("apps", "App", lucide.LayoutGrid(), fmt.Sprint(appCount))

			if showModules {
				ui.Box().Style(style.Height(1), style.Margin(6, 10), style.Background(theme.Line))
				navRow("modules", s.tr("Modules", "Modules"), lucide.Blocks(), fmt.Sprint(len(mods)))
			}

			ui.Spacer()
			// Subtle hidden developer unlock for Agent Lite Module Harness
			if !showModules {
				ui.Box().Key("ext-unlock-mod").Style(
					style.Padding(5, 10), style.Radius(8), style.Cursor(style.CursorPointer),
					style.Hover(style.Background(theme.SurfaceHigh)),
				).Role(ui.RoleButton).Label(s.tr("开发者模块接口", "Developer Modules")).Children(func() {
					ui.Text(s.tr("Agent Lite Module ···", "Agent Lite Module ···")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				}).OnClick(func() {
					st.showModulesNav = true
					st.tab = "modules"
					s.invalidate()
				})
			}
		})

		// Right content pane
		ui.Box().Key("c-ext-body").Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(theme.SurfaceLowest)).Children(func() {
			switch st.tab {
			case "skills":
				s.consoleSkillsView()
			case "hooks":
				s.consoleHooksView()
			case "connectors":
				ui.ScrollView().Key("c-ext-conn-scroll").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
					ui.Column().Style(style.MaxWidth(920), style.Width(style.Fill), style.Margin(0, style.AutoMargin), style.Padding(24, 28, 36, 28), style.Gap(16)).Children(func() {
						ui.Text("Connectors").Style(style.Font(theme.Display), style.FontSize(22), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("统一管理外部连接器与 MCP 工具服务。", "Manage external connectors and MCP tool servers in one place.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
						s.consoleSettingsConnectorsTab()
					})
				})
			case "im":
				s.consoleExtensionsIMTab()
			case "agent":
				s.consoleExtensionsAgentTab()
			case "apps":
				s.consoleExtensionsAppsTab()
			case "modules":
				s.consoleExtensionsModulesTab()
			default:
				s.consoleExtensionsPluginsTab(pluginBundles)
			}
		})
	})
}

type standardAgentPlugin struct {
	ID      string
	Name    string
	Version string
	Path    string
}

func (s *Shell) scanStandardAgentPlugins() []standardAgentPlugin {
	if s.mem == nil || strings.TrimSpace(s.mem.Root()) == "" {
		return nil
	}
	dir := filepath.Join(s.mem.Root(), "agent_plugins")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []standardAgentPlugin
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		out = append(out, standardAgentPlugin{
			ID:      e.Name(),
			Name:    e.Name(),
			Version: "1.0",
			Path:    p,
		})
	}
	return out
}

func (s *Shell) consoleExtensionsPluginsTab(bundles []standardAgentPlugin) {
	pluginDir := ""
	if s.mem != nil {
		pluginDir = filepath.Join(s.mem.Root(), "agent_plugins")
	}
	s.consolePage("c-ext-plugins", "Plugins",
		s.tr("兼容通用 Agent Plugins 标准包（打包 Skills、Hooks、Commands 与 MCP）。", "Standard Agent Plugin bundles packaging skills, hooks, commands, and MCP."),
		nil,
		func() {
			s.consoleCard("ext-plg-list", func() {
				if len(bundles) == 0 {
					ui.Text(s.tr("暂未安装标准 Agent Plugin", "No Agent Plugins installed yet")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("将遵循 Agent Plugins 标准的插件包放入以下目录即可自动加载：", "Drop standard Agent Plugin packages into this directory to load:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
					if pluginDir != "" {
						ui.Text(pluginDir).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3))
					}
					return
				}
				for _, b := range bundles {
					ui.Row().Key("ext-plg-"+b.ID).Style(
						style.Padding(10, 12), style.Radius(12), style.Gap(10), style.Align(style.Center),
						style.Background(theme.Paper2),
					).Children(func() {
						ui.Icon(lucide.Puzzle()).Style(style.FontSize(15), style.TextColor(s.consoleAccent().Primary))
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(b.Name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
							ui.Text(b.Path).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
						})
						s.consolePill("v"+b.Version, theme.SurfaceContainer, theme.Ink2)
					})
				}
			})
		},
	)
}

func (s *Shell) consoleExtensionsIMTab() {
	s.consolePage("c-ext-im", "IM",
		s.tr("将 Agent Lite 接入常用即时通讯工具，实现移动端随时协同。", "Connect Agent Lite to messaging platforms."),
		nil,
		func() {
			s.consoleCard("ext-im-soon", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Icon(lucide.MessageCircle()).Style(style.FontSize(16), style.TextColor(theme.Ink3))
					ui.Text(s.tr("即将支持", "Coming Soon")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
				})
				ui.Text(s.tr("飞书、企业微信、Slack、Telegram 等 IM 接入能力正在规划中，暂未启用。", "Feishu, WeCom, Slack, and Telegram integrations are planned for a future release.")).Style(
					style.FontSize(12.5), style.LineHeight(1.55), style.TextColor(theme.Ink2),
				)
			})
		},
	)
}

func (s *Shell) subagentProfiles() []agent.SubagentProfileInfo {
	if sp, ok := s.backend.(agent.SubagentProvider); ok && sp != nil {
		if list := sp.SubagentProfiles(); len(list) > 0 {
			return list
		}
	}
	// Headless / test fallback mirroring pi-go v1.9.1 built-in ext/subagent profiles.
	return []agent.SubagentProfileInfo{
		{Name: "scout", Aliases: []string{"explore", "explorer"}, Description: "快速只读代码库侦察，输出结构化上下文摘要", Source: "builtin", DefaultContext: "fresh", Tools: []string{"read", "grep", "find", "ls"}, ReadOnly: true},
		{Name: "reviewer", Aliases: []string{"review"}, Description: "基于证据的只读 diff / 代码 / 方案评审（P0/P1/P2）", Source: "builtin", DefaultContext: "fresh", Tools: []string{"read", "grep", "find", "ls"}, ReadOnly: true},
		{Name: "oracle", Aliases: []string{"advisor"}, Description: "高上下文架构与决策一致性顾问（默认 fork 共享父前缀 KV-Cache）", Source: "builtin", DefaultContext: "fork", Tools: []string{"read", "grep", "find", "ls"}, ReadOnly: true},
		{Name: "planner", Aliases: []string{"plan", "architect"}, Description: "只读架构设计与分步实施规划专家", Source: "builtin", DefaultContext: "fresh", Tools: []string{"read", "grep", "find", "ls"}, ReadOnly: true},
		{Name: "worker", Aliases: []string{"coder", "developer"}, Description: "专注代码实现与自测验证的执行专家", Source: "builtin", DefaultContext: "fresh", Tools: []string{"read", "bash", "edit", "write"}, ReadOnly: false},
		{Name: "delegate", Description: "轻量通用委派子代理，继承默认编码工具", Source: "builtin", DefaultContext: "fresh", Tools: []string{"read", "bash", "edit", "write"}, ReadOnly: false},
	}
}

func (s *Shell) consoleExtensionsAgentTab() {
	accent := s.consoleAccent()
	agents := []struct {
		id, name, badge, desc string
	}{
		{"main", s.tr("个人助理（Main Agent）", "Personal Assistant"), s.tr("默认", "Default"), s.tr("负责主聊天与普通对话，处理日常待办、日程、检索、卡片交付与后台派发。", "Handles Main Chat & regular threads, daily tools, cards, and background workers.")},
		{"workbench", s.tr("工作台执行专家（Workspace Agent）", "Workspace Engineer"), s.tr("工作台", "Workspace"), s.tr("面向代码仓库与深度项目任务，支持终端、代码变更审查与独立父子线程协作。", "Handles deep repo/workspace tasks with terminal, diff review, and parent-child threads.")},
		{"bg-worker", s.tr("后台专员（bgworker）", "Background Worker"), s.tr("后台任务卡片", "BG Cards"), s.tr("通过 bg_task_dispatch 在隔离上下文执行长耗时异步任务，完成后生成后台任务卡片并自动汇报。", "Runs non-blocking Personal Agent tasks via bg_task_dispatch and delivers Background Task cards.")},
		{"ideas-scanner", s.tr("主动洞察分析员（Ideas Analyzer）", "Ideas Analyzer"), s.tr("只读", "Read-only"), s.tr("周期性只读扫描工作区，仅在发现高价值遗漏时沉淀建议到「点子」。", "Periodic read-only workspace scanner that emits high-signal ideas only.")},
	}
	subProfiles := s.subagentProfiles()
	activeSubRuns := 0
	if sp, ok := s.backend.(agent.SubagentProvider); ok && sp != nil {
		activeSubRuns = sp.ActiveSubagentRuns()
	}
	s.consolePage("c-ext-agent", "Agent",
		s.tr("查看内置角色、后台专员（bgworker）与内置多专家子代理（subagent built-in）。", "Inspect core roles, bgworker background tasks, and built-in multi-specialist subagents."),
		nil,
		func() {
			s.consoleCard("ext-agent-list", func() {
				ui.Text(s.tr("核心角色与后台任务（bgworker）", "Core Roles & Background Worker")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
				for _, ag := range agents {
					ui.Column().Key("ext-ag-"+ag.id).Style(
						style.Padding(11, 13), style.Radius(12), style.Gap(4),
						style.Background(theme.Paper2),
					).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Icon(lucide.Bot()).Style(style.FontSize(14), style.TextColor(accent.Primary))
							ui.Text(ag.name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
							s.consolePill(ag.badge, accent.Container, accent.OnContainer)
						})
						ui.Text(ag.desc).Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink2))
					})
				}
			})

			s.consoleCard("ext-subagent-list", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("内置多专家子代理 · subagent Built-in (%d)", "Built-in Specialist Subagents (%d)"), len(subProfiles))).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					s.consolePill("pi-go 1.9.1", theme.OkBg, theme.OkFg)
					if activeSubRuns > 0 {
						s.consolePill(fmt.Sprintf(s.tr("运行中 %d", "%d running"), activeSubRuns), accent.Container, accent.OnContainer)
					}
				})
				ui.Text(s.tr(
					"多专家调研/编码/评审直接走内置 subagent 工具：context=\"fresh\" 启动全新隔离上下文，context=\"fork\" 临时镜像父对话前缀实现首轮 KV-Cache 复用（与 pi-go 对话树 Fork 新建永久分支会话不同，也不占用后台任务卡片 bgworker）。",
					"Multi-specialist recon/coding/review uses built-in subagent: context=\"fresh\" starts a clean child, while context=\"fork\" ephemerally shares the parent KV-Cache prefix (distinct from pi-go permanent session-tree Fork and bgworker cards).",
				)).Style(style.FontSize(11.5), style.LineHeight(1.5), style.TextColor(theme.Ink3))

				for _, sp := range subProfiles {
					ctxLabel := "context: fresh"
					ctxBg, ctxFg := theme.SurfaceLowest, theme.Ink2
					if strings.EqualFold(sp.DefaultContext, "fork") {
						ctxLabel = "context: fork (KV-Cache)"
						ctxBg, ctxFg = accent.Container, accent.OnContainer
					}
					ui.Column().Key("ext-sub-"+sp.Name).Style(
						style.Padding(11, 13), style.Radius(12), style.Gap(4),
						style.Background(theme.Paper2),
					).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Icon(lucide.Cpu()).Style(style.FontSize(14), style.TextColor(accent.Primary))
							ui.Text(sp.Name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
							s.consolePill(ctxLabel, ctxBg, ctxFg)
							if sp.ReadOnly {
								s.consolePill(s.tr("只读", "Read-only"), theme.OkBg, theme.OkFg)
							} else {
								s.consolePill(s.tr("可读写", "Read/Write"), theme.SurfaceLowest, theme.Ink2)
							}
							if sp.Source != "" && sp.Source != "builtin" {
								s.consolePill(sp.Source, theme.SurfaceLowest, theme.Ink3)
							}
						})
						if strings.TrimSpace(sp.Description) != "" {
							ui.Text(sp.Description).Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink2))
						}
					})
				}
			})
		},
	)
}

func (s *Shell) consoleExtensionsAppsTab() {
	accent := s.consoleAccent()
	s.consolePage("c-ext-apps", "App",
		s.tr("Agent Lite 自带小工具与由对话定制生成的专属 App（可随时打开或卸载自定义 App）。", "Built-in Agent Lite mini-apps and custom apps created in conversation."),
		nil,
		func() {
			if s.plugins == nil {
				return
			}
			var builtins, customs []struct{ id, name, desc, view string }
			for _, p := range s.plugins.All() {
				name, desc := s.appDisplay(p)
				item := struct{ id, name, desc, view string }{p.Manifest.ID, name, desc, p.Manifest.PrimaryView}
				if p.Builtin {
					builtins = append(builtins, item)
				} else {
					customs = append(customs, item)
				}
			}
			s.consoleCard("ext-apps-custom", func() {
				ui.Text(fmt.Sprintf(s.tr("自定义 App（%d）", "Custom Apps (%d)"), len(customs))).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
				if len(customs) == 0 {
					ui.Text(s.tr("暂无自定义 App，你可以在对话里让助理为你定制专属小工具。", "No custom apps yet. Ask the assistant to build one for you.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				}
				for _, a := range customs {
					a := a
					ui.Row().Key("ext-capp-"+a.id).Style(style.Padding(9, 12), style.Radius(10), style.Gap(8), style.Align(style.Center), style.Background(theme.Paper2)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(a.name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
							if a.desc != "" {
								ui.Text(oneLine(a.desc, 100)).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
							}
						})
						s.consoleQuietBtn("ext-capp-open-"+a.id, s.tr("打开", "Open"), func() {
							s.openAppManual(a.id, "user")
						})
					})
				}
			})
			s.consoleCard("ext-apps-builtin", func() {
				ui.Text(fmt.Sprintf(s.tr("自带小工具（%d）", "Built-in Mini-Apps (%d)"), len(builtins))).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
					for _, a := range builtins {
						a := a
						ui.Row().Key("ext-bapp-"+a.id).Style(
							style.Width(210), style.Padding(8, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
							style.Background(theme.Paper2),
						).Children(func() {
							ui.Icon(s.appIcon(a.view)).Style(style.FontSize(14), style.TextColor(accent.Primary), style.NoShrink(true))
							ui.Text(a.name).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
							s.consoleQuietBtn("ext-bapp-open-"+a.id, s.tr("打开", "Open"), func() {
								if sid, ok := s.builtinFragmentToSurface(a.view); ok {
									_ = s.DockSurfaceToBoard(sid)
								} else {
									s.openAppManual(a.id, "user")
								}
							})
						})
					}
				})
			})
		},
	)
}

func (s *Shell) consoleExtensionsModulesTab() {
	accent := s.consoleAccent()
	reg := s.moduleRegistry()
	mods := reg.All()
	modDir := s.modulesDir()

	s.consolePage("c-ext-modules", "Agent Lite Modules",
		s.tr("面向开发者的可插拔业务模块接口（Harness）：扩展「项目卡片分类」「模块专属页面」与「内置 SKILL + 原生动作」。Agent Lite 仅通过原生 API（module_control）操作已启用模块，模块代码与数据文件全程防篡改。", "Developer pluggable Harness interface: extend Project card categories, dedicated pages, and bundled SKILL + native actions. Agent Lite controls enabled modules via native API (module_control) while module code & data files remain tamper-proof."),
		func() {
			s.consoleQuietBtn("ext-mod-reload", s.tr("重新扫描 modules/", "Reload modules/"), func() {
				n := reg.ReloadFromDisk(modDir)
				s.syncModuleSkills()
				s.viewsSetNotice(fmt.Sprintf(s.tr("已扫描模块目录，加载 %d 个本地模块", "Scanned modules dir, loaded %d disk modules"), n))
			})
		},
		func() {
			s.consoleCard("ext-mod-list", func() {
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("已挂载模块（%d）", "Mounted Modules (%d)"), len(mods))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					if modDir != "" {
						ui.Text(modDir).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
					}
				})
				ui.Text(s.tr("防篡改沙箱保护：Agent Lite 可调用模块声明的原生 API 并唤起模块页面，禁止直接修改 modules/ 代码或 modules_data/ 数据文件。", "Tamper-proof sandbox: Agent Lite can invoke declared native actions and open module views, while direct edits to modules/ code or modules_data/ files are blocked.")).Style(
					style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3),
				)
				if len(mods) == 0 {
					ui.Text(s.tr("当前未安装外部业务模块。", "No external modules installed.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
					ui.Text(s.tr("开发者可通过 Go RegisterModule(AgentLiteModule{...}) 或在 modules/<id>/module.json 放置模块包，自由追加业务专属页面与项目卡片分组。", "Developers can register Go AgentLiteModule implementations or place modules/<id>/module.json to mount business pages and project card categories.")).Style(
						style.FontSize(12), style.LineHeight(1.55), style.TextColor(theme.Ink3),
					)
				}
				for _, m := range mods {
					m := m
					ui.Column().Key("ext-mod-"+m.ID).Style(
						style.Padding(12, 14), style.Radius(12), style.Gap(8),
						style.Background(theme.Paper2),
					).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
							sw("ext-mod-sw-"+m.ID, "Toggle "+m.Name, m.Enabled, func(next bool) {
								reg.SetEnabled(m.ID, next)
								s.syncModuleSkills()
								s.invalidate()
							})
							ui.Text(m.Name).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
							if m.Version != "" {
								s.consolePill("v"+m.Version, theme.SurfaceContainer, theme.Ink2)
							}
							if m.SourcePath != "" {
								s.consolePill(s.tr("动态安装", "Disk"), accent.Container, accent.OnContainer)
							} else {
								s.consolePill("Go SDK", theme.OkBg, theme.OkFg)
							}
							if strings.TrimSpace(m.SkillMarkdown) != "" || strings.TrimSpace(m.SkillName) != "" {
								skBadge := "SKILL"
								if sn := strings.TrimSpace(m.SkillName); sn != "" {
									skBadge = "SKILL · " + sn
								}
								s.consolePill(skBadge, accent.Container, accent.OnContainer)
							}
							if len(m.Actions) > 0 {
								s.consolePill(fmt.Sprintf(s.tr("%d 个原生动作", "%d Actions"), len(m.Actions)), theme.SurfaceContainer, theme.Ink2)
							}
							s.consolePill(s.tr("防篡改", "Tamper-proof"), theme.SurfaceContainer, theme.Ink3)
							ui.Spacer()
						})
						if m.Description != "" {
							ui.Text(m.Description).Style(style.FontSize(12), style.TextColor(theme.Ink2))
						}
						if len(m.Categories) > 0 {
							var names []string
							for _, c := range m.Categories {
								names = append(names, c.Label)
							}
							ui.Text(s.tr("项目分类扩展：", "Project categories: ")+strings.Join(names, " · ")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
						}
						if len(m.Actions) > 0 {
							ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
								ui.Text(s.tr("原生动作 API：", "Native Actions:")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
								for idx, act := range m.Actions {
									if idx >= 8 {
										s.consolePill(fmt.Sprintf("+%d", len(m.Actions)-8), theme.SurfaceContainer, theme.Ink3)
										break
									}
									lbl := act.Name
									if act.ReadOnly {
										lbl += " · RO"
									}
									s.consolePill(lbl, theme.SurfaceLowest, theme.Ink2)
								}
							})
						}
						if len(m.Pages) > 0 {
							ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
								ui.Text(s.tr("模块页面：", "Pages:")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
								for _, pg := range m.Pages {
									pg := pg
									s.consoleQuietBtn("ext-mod-pg-"+m.ID+"-"+pg.ID, pg.Title+" →", func() {
										s.console.activeModuleID = m.ID
										s.console.activeModulePageID = pg.ID
										s.consoleSwitchView(cViewModulePage)
									})
								}
							})
						}
					})
				}
			})
		},
	)
}
