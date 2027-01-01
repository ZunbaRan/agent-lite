package shell

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// ==================== AGENT LITE SETTINGS SHELL ====================
//
// One Settings surface for everything that used to be split between
// Settings and the separate 扩展 view:
//
//	[ 搜索设置 ]
//	通用 · 模型 · 快捷键 · 权限与隐私
//	Bots · 消息渠道 · 连接器 · MCP · Skill · 规则
//	▸ 更多
//	    自动化  定时简报 · Hooks · 记忆
//	    扩展    插件 · 子代理 · 应用 · 模组
//	    系统    团队与设备 · 开发者
//
// Ten rows show by default; nine sit under the 更多 fold, which is
// persisted and opens by itself when a folded page is navigated to.

// Settings tab ids.
const (
	setTabGeneral    = "appearance"
	setTabModels     = "models"
	setTabShortcuts  = "shortcuts"
	setTabPrivacy    = "privacy"
	setTabBots       = "bots"
	setTabChannels   = "channels"
	setTabConnectors = "connectors"
	setTabMCP        = "mcp"
	setTabSkills     = "skills"
	setTabRules      = "rules"
	setTabBriefings  = "briefings"
	setTabHooks      = "hooks"
	setTabMemory     = "memory"
	setTabPlugins    = "plugins"
	setTabAgents     = "agents"
	setTabApps       = "apps"
	setTabModules    = "modules"
	setTabTeam       = "team"
	setTabDeveloper  = "developer"
)

type settingsNavItem struct {
	id    string
	label string
	icon  *ui.SVG
	badge string // a count after the label ("" for none)
}

type settingsNavSection struct {
	title string // "" for the unlabelled top groups
	items []settingsNavItem
}

// canonSettingsTab maps any tab id ever used (old Settings tabs, the tabs of
// the retired 扩展 view) onto today's, and "" or an unknown id onto 通用.
func canonSettingsTab(tab string) string {
	switch strings.TrimSpace(tab) {
	case setTabGeneral, "general":
		return setTabGeneral
	case setTabModels, setTabShortcuts, setTabPrivacy, setTabBots, setTabChannels, setTabConnectors,
		setTabMCP, setTabSkills, setTabRules, setTabBriefings, setTabHooks, setTabMemory,
		setTabPlugins, setTabAgents, setTabApps, setTabModules, setTabTeam, setTabDeveloper:
		return strings.TrimSpace(tab)
	case "im":
		return setTabChannels
	case "agent":
		return setTabAgents
	case "app":
		return setTabApps
	case "domains":
		return setTabDeveloper
	case "dreams":
		return setTabMemory
	}
	return setTabModels
}

// extensionsTabToSettings is the redirect map of the retired 扩展 view.
func extensionsTabToSettings(tab string) string {
	switch tab {
	case "plugins", "":
		return setTabPlugins
	case "skills":
		return setTabSkills
	case "connectors":
		return setTabConnectors
	case "im":
		return setTabChannels
	case "agent":
		return setTabAgents
	case "hooks":
		return setTabHooks
	case "apps":
		return setTabApps
	case "modules":
		return setTabModules
	}
	return canonSettingsTab(tab)
}

// settingsNavTop is the two unlabelled groups that always show.
func (s *Shell) settingsNavTop() []settingsNavSection {
	return []settingsNavSection{
		{items: []settingsNavItem{
			{id: setTabGeneral, label: s.settingsTabLabel(setTabGeneral), icon: lucide.Sun()},
			{id: setTabModels, label: s.settingsTabLabel(setTabModels), icon: lucide.Cpu()},
			{id: setTabShortcuts, label: s.settingsTabLabel(setTabShortcuts), icon: lucide.Keyboard()},
			{id: setTabPrivacy, label: s.settingsTabLabel(setTabPrivacy), icon: lucide.ShieldCheck()},
		}},
		{items: []settingsNavItem{
			{id: setTabBots, label: s.settingsTabLabel(setTabBots), icon: lucide.Bot()},
			{id: setTabChannels, label: s.settingsTabLabel(setTabChannels), icon: lucide.MessageCircle()},
			{id: setTabConnectors, label: s.settingsTabLabel(setTabConnectors), icon: lucide.Plug()},
			{id: setTabMCP, label: s.settingsTabLabel(setTabMCP), icon: lucide.Server()},
			{id: setTabSkills, label: s.settingsTabLabel(setTabSkills), icon: lucide.Sparkles()},
			{id: setTabRules, label: s.settingsTabLabel(setTabRules), icon: iconRule},
		}},
	}
}

// settingsNavMore is the sections under the 更多 fold.
func (s *Shell) settingsNavMore() []settingsNavSection {
	dreams := ""
	if n := s.pendingDreamCount(); n > 0 {
		dreams = fmt.Sprint(n)
	}
	return []settingsNavSection{
		{title: s.tr("自动化", "Automation"), items: []settingsNavItem{
			{id: setTabBriefings, label: s.settingsTabLabel(setTabBriefings), icon: lucide.Clock()},
			{id: setTabHooks, label: s.settingsTabLabel(setTabHooks), icon: lucide.Zap()},
			{id: setTabMemory, label: s.settingsTabLabel(setTabMemory), icon: lucide.Brain(), badge: dreams},
		}},
		{title: s.tr("扩展", "Extend"), items: []settingsNavItem{
			{id: setTabPlugins, label: s.settingsTabLabel(setTabPlugins), icon: lucide.Puzzle()},
			{id: setTabAgents, label: s.settingsTabLabel(setTabAgents), icon: lucide.Network()},
			{id: setTabApps, label: s.settingsTabLabel(setTabApps), icon: lucide.LayoutGrid()},
			{id: setTabModules, label: s.settingsTabLabel(setTabModules), icon: lucide.Blocks()},
		}},
		{title: s.tr("系统", "System"), items: []settingsNavItem{
			{id: setTabTeam, label: s.settingsTabLabel(setTabTeam), icon: lucide.Users()},
			{id: setTabDeveloper, label: s.settingsTabLabel(setTabDeveloper), icon: lucide.Terminal()},
		}},
	}
}

// settingsTabFolded reports whether a tab's nav row sits under 更多.
func settingsTabFolded(tab string) bool {
	switch tab {
	case setTabBriefings, setTabHooks, setTabMemory, setTabPlugins, setTabAgents, setTabApps, setTabModules, setTabTeam, setTabDeveloper:
		return true
	}
	return false
}

// pendingDreamCount is the number of Memory Dream proposals awaiting review.
func (s *Shell) pendingDreamCount() int {
	if s.mem == nil {
		return 0
	}
	list, err := s.mem.ListDreamProposals()
	if err != nil {
		return 0
	}
	n := 0
	for _, p := range list {
		if p.Status == memory.DreamStatusPending {
			n++
		}
	}
	return n
}

// settingsMoreOpen reports whether the 更多 fold is open (persisted).
func (s *Shell) settingsMoreOpen() bool {
	ia := iaExt(s)
	if !ia.moreLoaded {
		ia.moreLoaded = true
		if s.settings != nil {
			ia.moreOpen = s.settings.get().SettingsMoreOpen
		}
	}
	return ia.moreOpen
}

func (s *Shell) setSettingsMoreOpen(open bool) {
	ia := iaExt(s)
	ia.moreLoaded = true
	if ia.moreOpen == open {
		return
	}
	ia.moreOpen = open
	if s.settings != nil {
		s.settings.update(func(x *Settings) { x.SettingsMoreOpen = open })
	}
}

// openSettingsTab is a click on a nav row: it opens the page clean, with no
// search and no highlighted target.
func (s *Shell) openSettingsTab(id string) {
	ve := viewsExt(s)
	ia := iaExt(s)
	ve.settingsTab = canonSettingsTab(id)
	ia.highlightSettingID = ""
	ia.lastBreadcrumbItem = ""
	ia.settingsQuery = ""
	s.setStr("console:set:query", &ia.settingsQuery, "")
	if settingsTabFolded(ve.settingsTab) {
		s.setSettingsMoreOpen(true)
	}
	s.invalidate()
}

// ==================== VIEW: SETTINGS ====================

func (s *Shell) consoleSettingsView() {
	ve := viewsExt(s)
	ia := iaExt(s)
	ve.settingsTab = canonSettingsTab(ve.settingsTab)
	// A folded page reached from outside (search, a deep link, a redirect)
	// opens 更多 once; the user can fold it again and it stays folded.
	if ia.moreSeenTab != ve.settingsTab {
		ia.moreSeenTab = ve.settingsTab
		if settingsTabFolded(ve.settingsTab) {
			s.setSettingsMoreOpen(true)
		}
	}

	// The Settings root hosts the pages' dialogs (弹窗卡片): they cover the
	// whole pane and the page under them does not move.
	s.consoleModalRoot("c-settings", ui.Row().Key("c-settings").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLowest), modalHostStyle(),
	), func() {
		withSettingsKit(func() {
			s.consoleSettingsSidebar()

			ui.Column().Key("c-set-right").Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(theme.SurfaceLowest)).Children(func() {
				s.consoleSettingsStickyHeader()
				ui.ScrollView().Key("c-set-scroll-"+ve.settingsTab).TrackScroll(s.consoleScrollState("set-page:"+ve.settingsTab)).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
					ui.Column().Key("c-set-pad").Style(
						style.Width(style.Fill), style.Padding(sgPagePadY-sgHeaderGap, sgPagePadX, sgPagePadY+24, sgPagePadX),
					).Children(func() {
						sgPage("c-set-body", func() {
							s.consoleSettingsNotice()
							s.consoleSettingsPage(ve.settingsTab)
						})
					})
				})
			})
		})
	})
}

// sgHeaderGap is how much of the page's top padding the header already gives.
const sgHeaderGap = 10

// consoleSettingsNotice is the one-line Quiet-M3E tonal notice a page action leaves.
func (s *Shell) consoleSettingsNotice() {
	ve := viewsExt(s)
	if ve.notice == "" {
		return
	}
	lk := curLook()
	ui.Row().Key("cv-notice").Style(
		style.Width(style.Fill), style.Padding(9, 14), style.Radius(lk.RInner), style.Gap(8),
		style.Align(style.Center), style.Background(lk.Accent.Container),
	).Children(func() {
		ui.Text(ve.notice).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(lk.Accent.OnContainer), style.Grow(1), style.MinWidth(0))
		ui.Box().Key("cv-notice-x").Style(
			style.Padding(2, 7), style.Radius(999), style.Cursor(style.CursorPointer),
			style.Hover(style.Background(lk.RowHover)),
		).Role(ui.RoleButton).Label(s.tr("关闭提示", "Dismiss")).Children(func() {
			ui.Text("×").Style(style.FontSize(13), style.FontWeight(600), style.TextColor(lk.Accent.OnContainer))
		}).OnClick(func() {
			ve.notice = ""
			s.invalidate()
		})
	})
}

// consoleSettingsPage draws one tab's page.
func (s *Shell) consoleSettingsPage(tab string) {
	switch tab {
	case setTabGeneral:
		s.consoleSettingsAppearanceTab()
	case setTabShortcuts:
		s.consoleSettingsShortcutsTab()
	case setTabPrivacy:
		s.consoleSettingsPrivacyTab()
	case setTabBots:
		s.consoleSettingsBotsTab()
	case setTabChannels:
		s.consoleSettingsChannelsTab()
	case setTabConnectors:
		s.consoleSettingsConnectorsTab()
	case setTabMCP:
		s.consoleSettingsMCPTab()
	case setTabSkills:
		s.consoleSkillsView()
	case setTabRules:
		s.consoleSettingsRulesTab()
	case setTabBriefings:
		s.consoleSettingsBriefingsTab()
	case setTabHooks:
		s.consoleHooksView()
	case setTabMemory:
		s.consoleSettingsMemoryTab()
	case setTabPlugins:
		s.consoleExtensionsPluginsTab(s.scanStandardAgentPlugins())
	case setTabAgents:
		s.consoleExtensionsAgentTab()
	case setTabApps:
		s.consoleExtensionsAppsTab()
	case setTabModules:
		s.consoleModulesHub()
	case setTabTeam:
		s.consoleSettingsTeamTab()
	case setTabDeveloper:
		s.consoleSettingsDeveloperTab()
	default:
		s.consoleSettingsModelsTab()
	}
}

// settingsInlinePage is consolePage inside Settings: the page keeps its
// description and its actions, and gives its title, scroll view and width
// to the Settings shell (the breadcrumb names the page).
func (s *Shell) settingsInlinePage(key, subtitle string, rightActions func(), body func()) {
	onBoard := s.currentSurfaceHost() == HostBoard
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(sgCardGap)).Children(func() {
		if subtitle != "" || rightActions != nil || onBoard {
			ui.Row().Key(key+"-hd").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(sgRowGapX)).Children(func() {
				ui.Text(subtitle).Style(
					style.FontSize(sgTextTitle), style.LineHeight(1.45), style.TextColor(theme.Ink3),
					style.Grow(1), style.MinWidth(0),
				)
				if rightActions != nil || onBoard {
					ui.Row().Style(style.Gap(sgInlineX), style.Align(style.Center), style.NoShrink(true)).Children(func() {
						if rightActions != nil {
							rightActions()
						}
						if onBoard {
							s.settingsTabTearOutBtn(canonSettingsTab(viewsExt(s).settingsTab))
						}
					})
				}
			})
		}
		body()
	})
}

// settingsTabTearOutBtn pops Settings page tab out as a floating card.
func (s *Shell) settingsTabTearOutBtn(tab string) {
	s.renderTearOutBtn("settings:"+tab, "set-tab-tear-"+tab)
}

// settingsTabUsesInlinePage reports the pages built with settingsInlinePage,
// whose own header holds the pop-out button. The rest show it beside the
// breadcrumb.
func settingsTabUsesInlinePage(tab string) bool {
	switch tab {
	case setTabSkills, setTabHooks, setTabPlugins, setTabAgents, setTabApps, setTabModules:
		return true
	}
	return false
}

// ==================== SIDEBAR ====================

func (s *Shell) consoleSettingsSidebar() {
	ve := viewsExt(s)
	ia := iaExt(s)
	lk := curLook()
	q := strings.TrimSpace(ia.settingsQuery)

	ui.Row().Key("c-set-side").Style(style.Width(sgNavW), style.Height(style.Fill), style.NoShrink(true)).Children(func() {
		ui.Column().Key("c-set-nav-col").Style(
			style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(theme.SurfaceLowest),
		).Children(func() {
			// Quiet-M3E filled capsule search bar at top of Settings rail
			ui.Row().Key("cset-filter-wrap").Style(
				style.Height(sgNavSearchH), style.Margin(16, 12, 10, 12), style.Padding(0, 12), style.Gap(7),
				style.Radius(999), style.Align(style.Center), style.NoShrink(true),
				style.Background(lk.Field), style.BorderWidth(1), style.BorderColor(style.Transparent),
				style.FocusWithin(style.Background(theme.SurfaceLowest), style.BorderColor(lk.Accent.Primary.Alpha(0.45))),
			).Children(func() {
				ui.Icon(iconSearch).Style(style.FontSize(13.5), style.TextColor(theme.Ink3), style.NoShrink(true))
				s.bindInput("console:set:query", &ia.settingsQuery, func(string) { s.invalidate() }).
					Placeholder(s.tr("搜索设置", "Search settings")).
					Label(s.tr("搜索设置", "Search settings")).
					Key("cset-filter-in").Style(
					style.Grow(1), style.MinWidth(0), style.FontSize(12.5), style.TextColor(theme.Ink),
					style.Background(style.Transparent), style.BorderWidth(0),
				)
				if q != "" {
					ui.Box().Key("cset-filter-clr").Style(style.Padding(0, 4), style.Radius(999), style.Cursor(style.CursorPointer)).
						Role(ui.RoleButton).Label(s.tr("清空搜索", "Clear search")).Children(func() {
						ui.Text("×").Style(style.FontSize(13), style.TextColor(theme.Ink3))
					}).OnClick(func() {
						s.clearConsoleSettingsQuery()
						s.invalidate()
					})
				}
			})

			ui.ScrollView().Key("c-set-nav-scroll").TrackScroll(s.consoleScrollState("set-nav")).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				ui.Column().Key("c-set-nav").Style(style.Width(style.Fill), style.Padding(0, 0, 16, 0), style.Gap(0)).Children(func() {
					if q != "" {
						s.consoleSettingsSearchResults(q)
						return
					}
					for i, sec := range s.settingsNavTop() {
						if i > 0 {
							ui.Box().Key(fmt.Sprintf("settab-gap-%d", i)).Style(style.Height(sgNavGroupGap), style.NoShrink(true))
						}
						for _, it := range sec.items {
							s.settingsNavRow(it, ve.settingsTab == it.id)
						}
					}
					ui.Box().Key("settab-gap-more").Style(style.Height(sgNavGroupGap), style.NoShrink(true))
					s.settingsMoreRow()
					if s.settingsMoreOpen() {
						for _, sec := range s.settingsNavMore() {
							ui.Text(sec.title).Key("settab-sec-"+sec.title).Style(
								style.FontSize(11.5), style.FontWeight(600),
								style.TextColor(theme.Ink3), style.Padding(14, 22, 4, 22), style.SingleLine(true),
							)
							for _, it := range sec.items {
								s.settingsNavRow(it, ve.settingsTab == it.id)
							}
						}
					}
				})
			})
		})
	})
}

// settingsNavRowStyle renders Agent Lite's MD3 SecContainer capsule pill indicator.
func settingsNavRowStyle(active bool) style.Attr {
	st := style.Of(
		style.Height(sgNavRowH), style.Margin(1, 12), style.Padding(0, 12), style.Radius(999), style.Gap(9),
		style.Align(style.Center), style.Cursor(style.CursorPointer), style.NoShrink(true),
	)
	if active {
		return style.Of(st, style.Background(theme.SecContainer))
	}
	return style.Of(st, style.Background(style.Transparent),
		style.Hover(style.Background(theme.SurfaceHigh)))
}

func (s *Shell) settingsNavRow(it settingsNavItem, active bool) {
	fg, fw := theme.Ink2, style.Weight(500)
	badgeBg, badgeFg := theme.SurfaceContainer, theme.Ink2
	if active {
		fg, fw = theme.OnSecContainer, style.Weight(600)
		badgeBg, badgeFg = theme.SurfaceLowest.Alpha(0.75), theme.OnSecContainer
	}
	ui.Row().Key("settab-" + it.id).Style(settingsNavRowStyle(active)).Role(ui.RoleButton).Label(it.label).Children(func() {
		ui.Icon(it.icon).Style(style.FontSize(14.5), style.TextColor(fg), style.NoShrink(true))
		ui.Text(it.label).Style(
			style.FontSize(12.5), style.LineHeight(1.25), style.FontWeight(fw), style.TextColor(fg),
			style.Grow(1), style.MinWidth(0), style.SingleLine(true),
		)
		if it.badge != "" {
			ui.Box().Key("settab-badge-"+it.id).Style(
				style.Padding(1, 7), style.Radius(999), style.Background(badgeBg), style.NoShrink(true),
			).Children(func() {
				ui.Text(it.badge).Style(style.FontSize(10.5), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(badgeFg))
			})
		}
	}).OnClick(func() { s.openSettingsTab(it.id) })
}

// settingsMoreRow is the 更多 fold: a nav row in muted ink whose chevron
// points right when folded and down when open.
func (s *Shell) settingsMoreRow() {
	open := s.settingsMoreOpen()
	chev := lucide.ChevronRight()
	if open {
		chev = lucide.ChevronDown()
	}
	lbl := s.tr("更多", "More")
	ui.Row().Key("settab-more").Style(settingsNavRowStyle(false)).Role(ui.RoleButton).Label(lbl).Children(func() {
		ui.Icon(chev).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true), style.Width(15))
		ui.Text(lbl).Style(style.FontSize(13), style.LineHeight(1.25), style.TextColor(theme.Ink3), style.Grow(1), style.SingleLine(true))
	}).OnClick(func() {
		s.setSettingsMoreOpen(!open)
		s.invalidate()
	})
}

// consoleSettingsSearchResults replaces the nav list while the search field
// has text: every matching setting across all pages, best first. A click
// opens the setting's page and rings the target.
func (s *Shell) consoleSettingsSearchResults(q string) {
	ia := iaExt(s)
	hits := s.searchConsoleSettings(q)
	ui.Text(fmt.Sprintf(s.tr("匹配到 %d 项设置", "%d matching settings"), len(hits))).Key("cset-search-results").Style(
		style.FontSize(sgTextCap), style.FontWeight(500), style.TextColor(theme.Ink3),
		style.Padding(4, 18, 6, 18), style.SingleLine(true),
	)
	if len(hits) == 0 {
		ui.Text(s.tr("未找到匹配项，试试「模型」「晚报」「飞书」「MCP」「剪贴板」。", "No match. Try model, briefing, MCP or clipboard.")).Key("cset-search-empty").Style(
			style.FontSize(sgTextDesc), style.LineHeight(1.45), style.TextColor(theme.Ink3), style.Padding(0, 18),
		)
		return
	}
	for _, h := range hits {
		h := h
		ui.Column().Key("cset-hit-"+h.ID).Style(
			style.Margin(1, 10), style.Padding(5, 8), style.Radius(sgNavRadius), style.Gap(1),
			style.Cursor(style.CursorPointer), style.Hover(style.Background(theme.RowHover())), style.NoShrink(true),
		).Role(ui.RoleButton).Label(h.Title).Children(func() {
			ui.Text(h.Title).Style(style.FontSize(sgTextTitle), style.LineHeight(1.3), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
			ui.Text(h.TabLabel).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
		}).OnClick(func() {
			s.NavigateToConsoleSetting(h.Tab, h.ID, ia.returnView)
		})
	}
}

// ==================== HEADER ====================

// consoleSettingsStickyHeader stays above the page's scroll view: the back
// button (when Settings was opened from elsewhere) and the breadcrumb. It
// has no rule under it; on its right is only the page's pop-out button, for
// pages without a header of their own.
func (s *Shell) consoleSettingsStickyHeader() {
	ve := viewsExt(s)
	ia := iaExt(s)

	// Leaving Settings clears the search, so coming back always opens clean.
	ui.OnCleanup(func() {
		if s.console.view != cViewSettings {
			s.clearConsoleSettingsQuery()
		}
	})

	ui.Row().Key("cset-sticky-wrap").Style(
		style.Width(style.Fill), style.Padding(16, sgPagePadX, 8, sgPagePadX), style.NoShrink(true),
		style.Background(theme.SurfaceLowest),
	).Children(func() {
		lk := curLook()
		ui.Row().Key("cset-head-bar").Style(
			style.Width(style.Fill), style.MaxWidth(sgPageMaxW), style.Margin(0, style.AutoMargin),
			style.Align(style.Center), style.Gap(8), style.MinHeight(mgBtnH),
		).Children(func() {
			ui.Row().Key("cset-crumb").Style(style.Gap(7), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
				crumb := func(txt string, last bool) {
					if last {
						ui.Text(txt).Style(style.Font(theme.Display), style.FontSize(15.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
						return
					}
					ui.Text(txt).Style(style.FontSize(13.5), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true))
				}
				sep := func() {
					ui.Text("/").Style(style.FontSize(13), style.TextColor(theme.Ink3))
				}
				located := ia.highlightSettingID != ""
				crumb(s.tr("设置", "Settings"), false)
				sep()
				crumb(s.settingsTabLabel(ve.settingsTab), !(located && ia.lastBreadcrumbItem != ""))
				if located {
					if ia.lastBreadcrumbItem != "" {
						sep()
						crumb(ia.lastBreadcrumbItem, true)
					}
					sgChip(s.tr("已定位", "Located"), lk.TonalBg, lk.Accent.Primary)
				}
			})
			if tab := canonSettingsTab(ve.settingsTab); !settingsTabUsesInlinePage(tab) {
				s.settingsTabTearOutBtn(tab)
			}
		})
	})
}
