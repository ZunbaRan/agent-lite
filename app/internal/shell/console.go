package shell

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/theme"
)

// Console is Agent Lite's full-sized desktop workstation mode (Mode 2: Team
// Agent Console + Mode 3: T3-style Workbench), sharing the exact same pi-go
// runtime, sessions, memory projects, files, inbox, ideas, todos, calendar,
// skills, and artifacts as Agent Lite's floating Mode 1.
//
// Visual direction: Quiet M3E (克制版 Material Design 3 Expressive) — warm-clean
// tonal Paper/Dark surfaces, single calm Slate accent (#435B8C / #8FAEE6),
// restrained desktop radii (14-18px), Agent Lite 4-dot mark, zero rainbow nav
// and zero thick colored border-left accent stripes.

const (
	consoleDefaultW = 1220
	consoleDefaultH = 780
	consoleMinW     = 940
	consoleMinH     = 620
	consoleSubrailW = 238
	consoleRightW   = 372
)

const (
	cViewChat          = "chat"
	cViewProjects      = "projects"
	cViewProjectDetail = "project-detail"
	cViewFiles         = "files"
	cViewInbox         = "inbox"
	cViewIdeas         = "ideas"
	cViewTasks         = "tasks"
	cViewCalendar      = "calendar"
	cViewSkills        = "skills"
	cViewResources     = "resources"
	cViewSettings      = "settings"
)

type consoleState struct {
	win  *mygo.Window
	open bool

	view          string
	subrailOpen   bool
	subrailQuery  string
	wbExpanded    bool
	addMenuOpen       bool
	hubMenuOpen       bool
	maximized         bool
	normalBounds      rect
	lastModeSwitchAt  time.Time
	inputDraft    string
	searchInput   string

	// Projects & developer-owned business slot state
	projectFilter    string // "all" | "shared" | "personal"
	activeProjectID  string
	projectDetailTab string // "business" | "files" | "rules"
	newProjOpen      bool
	newProjName      string
	newProjKind      string // "product-dev" | "client-delivery" | "growth-campaign" | "general"
	newProjDesc      string

	// Universal File Space state (strictly separated from Artifacts/资源库)
	fileSpaceScope   string // "team" | "personal"
	fileSpaceFolder  string // "all" | "base-common" | "bm-*"
	selectedFilePath string
	filePreviewBody  string

	// Quick-add todo draft in Inbox/待办
	newTodoDraft string

	// Mode 3: T3-style Workbench UI state
	wbDetailsOpen   bool
	wbTermOpen      bool
	wbRightOpen     bool
	wbRightTab      string // "launcher" | "diff" | "files" | "preview" | "skills"
	wbWorklogFolded map[int]bool
	wbStepOpen      map[string]bool
	wbPreviewFile   string
	wbDiffCache     []wbDiffFile
	wbDiffLoadedAt  time.Time
}

func (s *Shell) ensureConsoleState() {
	if s.console.view == "" {
		s.console.view = cViewChat
		s.console.subrailOpen = true
		s.console.wbExpanded = true
		s.console.projectFilter = "all"
		s.console.projectDetailTab = "business"
		s.console.newProjKind = "product-dev"
		s.console.fileSpaceScope = "team"
		s.console.fileSpaceFolder = "all"
		s.console.wbRightTab = "launcher"
	}
	if s.console.wbWorklogFolded == nil {
		s.console.wbWorklogFolded = map[int]bool{}
	}
	if s.console.wbStepOpen == nil {
		s.console.wbStepOpen = map[string]bool{}
	}
}

// IsConsoleVisible reports whether the full desktop Console window is visible.
func (s *Shell) IsConsoleVisible() bool {
	if s.console.win != nil {
		return s.console.win.IsVisible()
	}
	return s.console.open
}

// ShowConsole opens (or focuses) the native Agent Lite Console workstation window.
func (s *Shell) ShowConsole(source string) {
	s.ensureConsoleState()
	s.console.open = true
	s.console.addMenuOpen = false
	s.console.hubMenuOpen = false
	if s.panel != nil && s.panel.IsVisible() {
		s.hidePanel()
	}
	if s.liteVisible() {
		s.hideLite()
	}
	if s.panel == nil {
		// Headless unit-test mode
		s.invalidate()
		return
	}
	if s.console.win == nil {
		d := mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint())
		w := d.WorkArea
		cw := min(consoleDefaultW, max(consoleMinW, w.Width-80))
		ch := min(consoleDefaultH, max(consoleMinH, w.Height-70))
		cx := w.X + (w.Width-cw)/2
		cy := w.Y + (w.Height-ch)/2

		s.console.win = mygo.NewWindow(mygo.WindowOptions{
			Title:     "Agent Lite Console",
			Hidden:    true,
			Frameless: true,
			Width:     cw,
			Height:    ch,
			MinWidth:  consoleMinW,
			MinHeight: consoleMinH,
			StateKey:  "console",
			Content:   ui.View(s.ConsoleView),
		})
		s.console.win.SetPosition(cx, cy)
		s.console.win.OnClose(func(e *mygo.CloseEvent) {
			if s.quitting {
				return
			}
			e.PreventDefault()
			s.HideConsole()
		})
	}
	s.console.win.Show()
	s.console.win.Focus()
	s.usage.log("console_open", map[string]any{"source": source})
	s.invalidate()
}

// HideConsole hides the desktop Console window cleanly without quitting Agent Lite.
func (s *Shell) HideConsole() {
	s.console.open = false
	s.console.addMenuOpen = false
	s.console.hubMenuOpen = false
	if s.console.win != nil && s.console.win.IsVisible() {
		s.console.win.Hide()
	}
	s.invalidate()
}

// ToggleConsole toggles visibility of the desktop Console window.
func (s *Shell) ToggleConsole(source string) {
	if s.IsConsoleVisible() {
		s.HideConsole()
		return
	}
	s.ShowConsole(source)
}

// SwitchToLiteFromConsole collapses Mode 2/3 Console back into Mode 1 Agent Lite floating companion.
func (s *Shell) SwitchToLiteFromConsole() {
	s.console.lastModeSwitchAt = time.Now()
	if s.settings != nil {
		s.settings.update(func(x *Settings) { x.Ball = true })
	}
	if s.ball != nil {
		s.showBall()
	}
	// Show and focus Lite BEFORE hiding Console so macOS focus transfers cleanly
	// without firing an accidental outside-click blur dismissal.
	s.showLite("console")
	if s.lite.win != nil {
		s.lite.win.Focus()
	}
	s.HideConsole()
}

// StartWorkbenchSession creates a new T3-style Workbench session backed by pi-go
// and switches the Console straight into Mode 3 Workbench.
func (s *Shell) StartWorkbenchSession(title string) SessionRecord {
	s.ensureConsoleState()
	now := s.data.Now()
	if strings.TrimSpace(title) == "" {
		n := len(s.workbenchSessions()) + 1
		title = fmt.Sprintf(s.tr("工作台会话 %d", "Workbench %d"), n)
	}
	s.abortActiveTurnForSwitch()
	s.stashCurrentSession()

	rec := SessionRecord{
		ID:        fmt.Sprintf("wb-%d", now.UnixNano()),
		Kind:      "workbench",
		Title:     strings.TrimSpace(title),
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.sess.records = append(s.sess.records, rec)
	s.sess.activeID = rec.ID
	s.sess.scopeSent = false
	s.sess.mountedSig = ""
	s.chat.msgs = nil
	s.chat.chips = nil
	s.chat.sessionLang = ""
	s.chat.running = false
	s.chat.tool = ""
	s.saveSessions()
	s.console.view = cViewChat
	s.console.addMenuOpen = false
	s.console.wbRightOpen = false
	s.console.wbDetailsOpen = false
	s.refreshWorkbenchDiff()
	s.invalidate()
	return rec
}

func (s *Shell) workbenchSessions() []SessionRecord {
	var out []SessionRecord
	for _, r := range s.sess.records {
		if r.Kind == "workbench" {
			out = append(out, r)
		}
	}
	return out
}

func (s *Shell) regularSideSessions() []SessionRecord {
	var out []SessionRecord
	for _, r := range s.sess.records {
		if r.ID != mainSessionID && r.Kind != "workbench" {
			out = append(out, r)
		}
	}
	return out
}

func (s *Shell) isWorkbenchSessionActive() bool {
	rec := s.activeSession()
	return rec != nil && rec.Kind == "workbench"
}

func (s *Shell) consoleAccent() theme.SeedPalette {
	// Quiet M3E: unified single Slate accent across the entire desktop Console chrome.
	return theme.Seed(theme.SeedSlate)
}

func (s *Shell) consoleSwitchView(view string) {
	s.ensureConsoleState()
	s.console.view = view
	s.console.hubMenuOpen = false
	s.console.addMenuOpen = false
	s.console.wbDetailsOpen = false
	s.invalidate()
}

func (s *Shell) consoleToggleMaximize() {
	if s.console.win == nil {
		return
	}
	if s.console.maximized {
		if s.console.normalBounds.Width > 0 {
			s.console.win.SetBounds(s.console.normalBounds)
		}
		s.console.maximized = false
	} else {
		s.console.normalBounds = s.console.win.Bounds()
		d := mygo.Screen.DisplayMatching(s.console.normalBounds)
		s.console.win.SetBounds(d.WorkArea)
		s.console.maximized = true
	}
	s.invalidate()
}

// ConsoleView is the root mygo View for the unified native desktop Console + Workbench.
func (s *Shell) ConsoleView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	s.ensureConsoleState()

	ui.Shortcut(ui.Cmd, ui.KeyB, func() {
		s.console.subrailOpen = !s.console.subrailOpen
		s.invalidate()
	})
	ui.Shortcut(ui.Cmd, ui.KeyN, func() {
		s.startSideChat("", "")
		s.console.view = cViewChat
		s.invalidate()
	})
	ui.Shortcut(ui.Cmd, ui.KeyComma, func() {
		s.consoleSwitchView(cViewSettings)
	})
	ui.Shortcut(0, ui.KeyEscape, func() {
		if s.console.hubMenuOpen || s.console.addMenuOpen || s.console.wbDetailsOpen {
			s.console.hubMenuOpen = false
			s.console.addMenuOpen = false
			s.console.wbDetailsOpen = false
			s.invalidate()
		}
	})

	inSig := s.strSig("console:input", &s.console.inputDraft)
	searchSig := s.strSig("console:search", &s.console.searchInput)

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()

			ui.Row().Key("console-root").Style(
				style.Width(style.Fill), style.Height(style.Fill),
				style.Background(theme.Paper),
			).Children(func() {
				// Left collapsible Subrail (shown in Chat / Workbench view)
				if s.console.view == cViewChat && s.console.subrailOpen {
					s.consoleSubrail(searchSig)
				}

				// Main stage: Topbar + View body
				ui.Column().Key("console-stage").Style(
					style.Grow(1), style.MinWidth(0), style.Height(style.Fill),
					style.Background(theme.Paper), style.Position(style.Relative),
				).Children(func() {
					s.consoleTopBar()

					// Active View Body
					ui.Box().Key("console-body").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
						switch s.console.view {
						case cViewProjects:
							s.consoleProjectsView()
						case cViewProjectDetail:
							s.consoleProjectDetailView()
						case cViewFiles:
							s.consoleFilesView()
						case cViewInbox:
							s.consoleInboxView()
						case cViewIdeas:
							s.consoleIdeasView()
						case cViewTasks:
							s.consoleTasksView()
						case cViewCalendar:
							s.consoleCalendarView()
						case cViewSkills:
							s.consoleSkillsView()
						case cViewResources:
							s.consoleResourcesView()
						case cViewSettings:
							s.consoleSettingsView()
						default:
							if s.isWorkbenchSessionActive() {
								s.consoleWorkbenchView(inSig)
							} else {
								s.consoleChatView(inSig)
							}
						}
					})

					// Floating Hub Dropdown Overlay (点子 / 任务 / 日程 / 技能 / 资源库)
					if s.console.hubMenuOpen {
						s.consoleHubPopover()
					}
				})
			})
		})
	})
}

// ==================== TOP BAR (QUIET M3E SINGLE-ACCENT CHROME) ====================

func (s *Shell) consoleTopBar() {
	c := ui.Current()
	accent := s.consoleAccent()
	busy := s.chat.running || s.chat.status == agent.Busy

	ui.Column().Key("c-topbar-wrap").Style(style.Width(style.Fill), style.NoShrink(true)).Children(func() {
		ui.Row().Key("c-topbar").Style(
			style.Height(52), style.Padding(0, 16), style.Align(style.Center),
			style.Background(theme.Paper), style.NoShrink(true),
		).DragWindow().Children(func() {
		// Left cluster: macOS window controls + Agent Lite 4-dot mark + Subrail toggle + Title
		ui.Row().Key("c-top-left").Style(style.Gap(10), style.Align(style.Center), style.Grow(1), style.MinWidth(0)).Children(func() {
			// Traffic lights
			ui.Row().Key("c-dots").Style(style.Gap(7), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				dot := func(k, lbl string, col style.Color, fn func()) {
					ui.Box().Key(k).Style(
						style.Width(12), style.Height(12), style.Radius(6),
						style.Background(col), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(lbl).OnClick(fn)
				}
				dot("c-close", s.tr("隐藏控制台", "Hide Console"), style.Hex("#FF5F57"), s.HideConsole)
				dot("c-min", s.tr("切换至轻浮窗", "Switch to Lite"), style.Hex("#FEBC2E"), s.SwitchToLiteFromConsole)
				dot("c-max", s.tr("最大化 / 还原", "Zoom Window"), style.Hex("#28C840"), s.consoleToggleMaximize)
			})

			// Agent Lite 4-Dot Mark (brand unification across all 3 modes!)
			ui.Box().Key("c-brand").Style(
				style.Width(26), style.Height(26), style.Radius(8),
				style.Background(theme.Paper2), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label("Agent Lite").Tooltip(s.tr("返回主聊天", "Back to Main Chat")).Children(func() {
				ui.Box().Style(style.Margin(style.AutoMargin)).Children(func() {
					theme.Mark(5.5, busy, c.Now())
				})
			}).OnClick(func() {
				s.switchSession(mainSessionID)
				s.consoleSwitchView(cViewChat)
			})

			// Subrail toggle button
			subOn := s.console.view == cViewChat && s.console.subrailOpen
			iconBtn("c-subrail-btn", s.tr("展开 / 收起会话栏 (⌘B)", "Toggle Sidebar (⌘B)"), iconSidebar, iconStyle{
				size: 28, fg: theme.Ink2, hover: theme.Paper2, iconPx: 15,
				on: accent.Container, onFg: accent.OnContainer, isOn: subOn,
			}).OnClick(func() {
				if s.console.view != cViewChat {
					s.console.subrailOpen = true
					s.consoleSwitchView(cViewChat)
					return
				}
				s.console.subrailOpen = !s.console.subrailOpen
				s.invalidate()
			})

			// Subtle active session title
			titleTxt := s.consoleHeaderTitle()
			if titleTxt != "" {
				ui.Text(titleTxt).Style(
					style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2),
					style.SingleLine(true), style.Grow(1), style.MinWidth(0),
				)
			}
		})

		// Center Navigation Capsule: [ 对话 | 项目 | 文件 | 待办 • | ⌄ ]
		// Quiet M3E: elevated Paper active pill + single Slate accent, NEVER black, NEVER rainbow.
		ui.Row().Key("c-center-nav").Style(
			style.Padding(3, 4), style.Gap(2), style.Radius(999),
			style.Background(theme.Paper2), style.Align(style.Center), style.NoShrink(true),
		).Children(func() {
			navPill := func(id, label string, active bool, dot bool, onClick func()) {
				bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(600)
				if active {
					bg, fg, fw = theme.Elevated, accent.Primary, style.Weight(700)
					if theme.Skin() == theme.SkinDark {
						bg = theme.Paper3
					}
				}
				ui.Row().Key("cnav-"+id).Style(
					style.Height(28), style.Padding(0, 14), style.Radius(999), style.Gap(5),
					style.Align(style.Center), style.Background(bg),
					style.Hover(style.Background(func() style.Color {
						if active {
							return bg
						}
						return theme.Paper3
					}())),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(label).Children(func() {
					ui.Text(label).Style(style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
					if dot {
						ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(theme.Tomato))
					}
				}).OnClick(onClick)
			}

			ibxCount := s.consolePendingCount()
			navPill("chat", s.tr("对话", "Chat"), s.console.view == cViewChat, false, func() { s.consoleSwitchView(cViewChat) })
			navPill("projects", s.tr("项目", "Projects"), s.console.view == cViewProjects || s.console.view == cViewProjectDetail, false, func() { s.consoleSwitchView(cViewProjects) })
			navPill("files", s.tr("文件", "Files"), s.console.view == cViewFiles, false, func() { s.consoleSwitchView(cViewFiles) })
			navPill("inbox", s.tr("待办", "Inbox"), s.console.view == cViewInbox, ibxCount > 0, func() { s.consoleSwitchView(cViewInbox) })

			// Hub dropdown chevron button (点子 / 任务 / 日程 / 技能 / 资源库)
			hubActive := s.isConsoleHubView()
			hubLabel := s.consoleHubLabel()
			hubBg, hubFg := style.Transparent, theme.Ink2
			if hubActive || s.console.hubMenuOpen {
				hubBg, hubFg = theme.Elevated, accent.Primary
				if theme.Skin() == theme.SkinDark {
					hubBg = theme.Paper3
				}
			}
			ui.Row().Key("cnav-hub").Style(
				style.Height(28), style.Padding(0, 10), style.Radius(999), style.Gap(4),
				style.Align(style.Center), style.Background(hubBg),
				style.Hover(style.Background(theme.Paper3)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("更多模块", "More")).Children(func() {
				if hubLabel != "" {
					ui.Text(hubLabel).Style(style.FontSize(12.5), style.FontWeight(700), style.TextColor(hubFg), style.SingleLine(true))
				}
				ui.Icon(lucide.ChevronDown()).Style(style.FontSize(13), style.TextColor(hubFg))
			}).OnClick(func() {
				s.console.hubMenuOpen = !s.console.hubMenuOpen
				s.console.addMenuOpen = false
				s.invalidate()
			})
		})

		// Right cluster: Mode 1 轻浮窗 button + Paper/Dark skin toggle + Settings
		ui.Row().Key("c-top-right").Style(style.Gap(6), style.Align(style.Center), style.Grow(1), style.Justify(style.End), style.NoShrink(true)).Children(func() {
			// Collapse to Mode 1: Agent Lite floating companion
			ui.Row().Key("c-tolite").Style(
				style.Height(28), style.Padding(0, 10), style.Radius(9), style.Gap(5),
				style.Align(style.Center), style.Background(theme.Paper2),
				style.Hover(style.Background(theme.Paper3)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("轻浮窗", "Lite Mode")).Tooltip(s.tr("收起为 Agent Lite 桌面轻浮窗", "Switch to Agent Lite floating companion")).Children(func() {
				ui.Icon(iconWindow).Style(style.FontSize(13), style.TextColor(theme.Ink2))
				ui.Text(s.tr("轻浮窗", "Lite")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true))
			}).OnClick(s.SwitchToLiteFromConsole)

			// Quick Skin Toggle (Paper <-> Dark)
			isDark := theme.Skin() == theme.SkinDark
			skinIcon := lucide.Moon()
			skinTip := s.tr("切换至深墨模式", "Switch to Dark Ink")
			if isDark {
				skinIcon = lucide.Sun()
				skinTip = s.tr("切换至纸面模式", "Switch to Paper")
			}
			iconBtn("c-skin", skinTip, skinIcon, iconStyle{
				size: 28, fg: theme.Ink2, hover: theme.Paper2, iconPx: 14,
			}).OnClick(func() {
				next := theme.SkinDark
				if theme.Skin() == theme.SkinDark {
					next = theme.SkinPaper
				}
				theme.SetSkin(next)
				s.settings.update(func(x *Settings) { x.Theme = next })
				s.themeSig().Set(theme.Pieces())
				s.invalidate()
			})

			// Settings button
			iconBtn("c-settings", s.tr("系统设置与业务扩展边界", "Settings & Extension Slots"), iconGear, iconStyle{
				size: 28, fg: theme.Ink2, hover: theme.Paper2, turn: 90, iconPx: 15,
				on: accent.Container, onFg: accent.OnContainer, isOn: s.console.view == cViewSettings,
			}).OnClick(func() {
				s.consoleSwitchView(cViewSettings)
			})
		})
	})
	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
	})
}

func (s *Shell) consoleHeaderTitle() string {
	switch s.console.view {
	case cViewChat:
		if s.isMainSession() {
			return s.tr("主聊天", "Main Chat")
		}
		if rec := s.activeSession(); rec != nil {
			return rec.Title
		}
		return ""
	case cViewProjectDetail:
		if s.mem != nil && s.console.activeProjectID != "" {
			if p, err := s.mem.GetProject(s.console.activeProjectID); err == nil {
				return p.Title
			}
		}
		return s.tr("项目详情", "Project")
	default:
		return ""
	}
}

func (s *Shell) isConsoleHubView() bool {
	switch s.console.view {
	case cViewIdeas, cViewTasks, cViewCalendar, cViewSkills, cViewResources:
		return true
	}
	return false
}

func (s *Shell) consoleHubLabel() string {
	switch s.console.view {
	case cViewIdeas:
		return s.tr("点子", "Ideas")
	case cViewTasks:
		return s.tr("任务", "Tasks")
	case cViewCalendar:
		return s.tr("日程", "Calendar")
	case cViewSkills:
		return s.tr("技能", "Skills")
	case cViewResources:
		return s.tr("资源库", "Artifacts")
	default:
		return ""
	}
}

func (s *Shell) consolePendingCount() int {
	n := 0
	if s.data != nil && s.data.Inbox != nil {
		n += s.data.Inbox.PendingCount()
	}
	if s.data != nil && s.data.Todos != nil {
		n += len(s.data.Todos.List(apps.FilterOpen))
	}
	return n
}

func (s *Shell) consoleHubPopover() {
	accent := s.consoleAccent()
	ui.Column().Key("c-hub-pop").Style(
		style.Position(style.Absolute), style.Top(54), style.Left(0), style.Right(0),
		style.Align(style.Center), style.ZIndex(40),
	).PassThrough(true).Children(func() {
		ui.Column().Key("c-hub-card").Style(
			style.Width(212), style.Padding(6), style.Radius(14), style.Gap(2),
			style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(style.BoxShadow{X: 0, Y: 14, Blur: 32, Spread: -8, Color: style.RGBA(0, 0, 0, 0.18)}),
		).Children(func() {
			row := func(id, label string, ico *ui.SVG, badge string) {
				active := s.console.view == id
				bg, fg := style.Transparent, theme.Ink
				if active {
					bg, fg = accent.Container, accent.OnContainer
				}
				ui.Row().Key("hub-"+id).Style(
					style.Padding(8, 10), style.Radius(10), style.Gap(9), style.Align(style.Center),
					style.Background(bg), style.Hover(style.Background(theme.Paper2)),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(label).Children(func() {
					ui.Box().Style(style.Width(24), style.Height(24), style.Radius(7), style.Background(theme.Paper2), style.NoShrink(true)).Children(func() {
						ui.Icon(ico).Style(style.FontSize(13), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
					})
					ui.Text(label).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(fg), style.Grow(1), style.SingleLine(true))
					if badge != "" {
						ui.Box().Style(style.Padding(1, 7), style.Radius(999), style.Background(accent.Container)).Children(func() {
							ui.Text(badge).Style(style.FontSize(10.5), style.FontWeight(700), style.TextColor(accent.OnContainer))
						})
					}
				}).OnClick(func() {
					s.consoleSwitchView(id)
				})
			}
			ideasCnt := ""
			if s.data != nil && s.data.Ideas != nil {
				if n := s.data.Ideas.ActiveCount(); n > 0 {
					ideasCnt = fmt.Sprint(n)
				}
			}
			row(cViewIdeas, s.tr("点子", "Ideas"), lucide.Lightbulb(), ideasCnt)
			row(cViewTasks, s.tr("任务", "Tasks"), lucide.CircleCheck(), "")
			row(cViewCalendar, s.tr("日程", "Calendar"), lucide.Calendar(), "")
			row(cViewSkills, s.tr("技能", "Skills"), iconSpark, "")
			row(cViewResources, s.tr("资源库", "Artifacts"), lucide.Layers(), "")
		})
	})
}

// ==================== LEFT SUBRAIL (MAIN CHAT + WORKBENCH GROUP + SIDE CHATS) ====================

func (s *Shell) consoleSubrail(searchSig *ui.Signal[string]) {
	accent := s.consoleAccent()
	inMain := s.isMainSession()
	wbs := s.workbenchSessions()
	sides := s.regularSideSessions()
	q := strings.ToLower(strings.TrimSpace(searchSig.Get()))

	ui.Row().Key("c-subrail-wrap").Style(style.Height(style.Fill), style.NoShrink(true)).Children(func() {
		ui.Column().Key("c-subrail").Style(
			style.Width(consoleSubrailW), style.Height(style.Fill),
			style.Background(theme.Paper2),
			style.Padding(12, 10, 12, 10), style.Gap(8), style.NoShrink(true),
			style.Position(style.Relative),
		).Children(func() {
		// Search bar
		ui.Row().Key("c-sr-search").Style(
			style.Height(32), style.Padding(0, 10), style.Radius(999), style.Gap(6),
			style.Align(style.Center), style.Background(theme.Elevated),
			style.BorderWidth(1), style.BorderColor(theme.Line), style.NoShrink(true),
		).Children(func() {
			ui.Icon(iconSearch).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
			ui.TextInput(searchSig).Placeholder(s.tr("搜索会话或工作台", "Search threads")).Style(
				style.Grow(1), style.MinWidth(0), style.FontSize(12),
				style.Background(style.Transparent), style.BorderWidth(0), style.Padding(0),
			)
		})

		// Prominent Main Chat Card
		mainBg := style.Transparent
		mainBorder := style.Transparent
		if inMain {
			mainBg = theme.Elevated
			mainBorder = theme.Line
		}
		ui.Row().Key("c-sr-main").Style(
			style.Padding(9, 10), style.Radius(11), style.Gap(9), style.Align(style.Center),
			style.Background(mainBg), style.BorderWidth(1), style.BorderColor(mainBorder),
			style.Hover(style.Background(theme.Elevated)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("主聊天", "Main Chat")).Children(func() {
			// Icon keeps stable soft Slate tone whether active or not
			ui.Box().Style(style.Width(26), style.Height(26), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
				ui.Icon(lucide.MessageSquare()).Style(style.FontSize(13), style.TextColor(accent.Primary), style.Margin(style.AutoMargin))
			})
			ui.Text(s.tr("主聊天", "Main Chat")).Style(
				style.FontSize(13), style.FontWeight(func() style.Weight {
					if inMain {
						return 700
					}
					return 600
				}()), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true),
			)
		}).OnClick(func() {
			s.switchSession(mainSessionID)
			s.consoleSwitchView(cViewChat)
		})

		// Hairline divider + Add button (普通对话 / 工作台会话)
		ui.Row().Key("c-sr-div").Style(style.Gap(8), style.Align(style.Center), style.Padding(2, 2), style.NoShrink(true)).Children(func() {
			ui.Box().Style(style.Grow(1), style.Height(1), style.Background(theme.Line))
			iconBtn("c-sr-add", s.tr("新建对话或工作台", "New Chat or Workbench"), iconPlus, iconStyle{
				size: 24, fg: theme.Ink2, hover: theme.Paper3, iconPx: 13,
				on: accent.Container, onFg: accent.OnContainer, isOn: s.console.addMenuOpen,
			}).OnClick(func() {
				s.console.addMenuOpen = !s.console.addMenuOpen
				s.console.hubMenuOpen = false
				s.invalidate()
			})
		})

		// Inline Add Popover (when open)
		if s.console.addMenuOpen {
			ui.Column().Key("c-add-pop").Style(
				style.Padding(6), style.Radius(12), style.Gap(3),
				style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
				style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 22, Spread: -6, Color: style.RGBA(0, 0, 0, 0.14)}),
				style.NoShrink(true),
			).Children(func() {
				addOpt := func(k, title, sub string, ico *ui.SVG, fn func()) {
					ui.Row().Key(k).Style(
						style.Padding(7, 8), style.Radius(9), style.Gap(8), style.Align(style.Center),
						style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(title).Children(func() {
						ui.Box().Style(style.Width(26), style.Height(26), style.Radius(7), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
							ui.Icon(ico).Style(style.FontSize(13), style.TextColor(accent.Primary), style.Margin(style.AutoMargin))
						})
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
							ui.Text(title).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(theme.Ink), style.SingleLine(true))
							ui.Text(sub).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
						})
					}).OnClick(fn)
				}
				addOpt("add-side", s.tr("普通对话", "New Side Chat"), s.tr("轻量 IM 对话与协作", "Lightweight side thread"), lucide.MessageSquare(), func() {
					s.console.addMenuOpen = false
					s.startSideChat("", "")
					s.consoleSwitchView(cViewChat)
				})
				addOpt("add-wb", s.tr("工作台会话", "New Workbench"), s.tr("无框工具流 · Diff · 终端", "Borderless tools · Diff · Terminal"), lucide.Folder(), func() {
					s.StartWorkbenchSession("")
				})
			})
		}

		// Scrollable Workbench Group + Side Chats
		ui.ScrollView().Key("c-sr-list").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
			ui.Column().Style(style.Gap(4)).Children(func() {
				// Flat unboxed Workbench Group (icon stays soft Slate when selected!)
				ui.Row().Key("c-wb-hd").Style(
					style.Padding(7, 8), style.Radius(10), style.Gap(8), style.Align(style.Center),
					style.Hover(style.Background(theme.Paper3)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("工作台", "Workbench")).Children(func() {
					ui.Box().Style(style.Width(26), style.Height(26), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
						ui.Icon(lucide.Folder()).Style(style.FontSize(13), style.TextColor(accent.Primary), style.Margin(style.AutoMargin))
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
						ui.Text(s.tr("工作台", "Workbench")).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(theme.Ink), style.SingleLine(true))
						sub := s.tr("点击新建专业工作台", "Click + for execution thread")
						if len(wbs) > 0 {
							sub = wbs[0].Title
						}
						ui.Text(sub).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
					chev := iconNext
					if s.console.wbExpanded {
						chev = lucide.ChevronDown()
					}
					ui.Icon(chev).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				}).OnClick(func() {
					s.console.wbExpanded = !s.console.wbExpanded
					s.invalidate()
				})

				if s.console.wbExpanded {
					ui.Column().Key("c-wb-items").Style(style.Padding(0, 0, 4, 14), style.Gap(2)).Children(func() {
						ui.Row().Key("c-wb-new").Style(
							style.Padding(5, 8), style.Radius(8), style.Gap(5), style.Align(style.Center),
							style.Hover(style.Background(theme.Paper3)), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(s.tr("新建工作台会话", "New Workbench Session")).Children(func() {
							ui.Icon(iconPlus).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
							ui.Text(s.tr("新会话", "New thread")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
						}).OnClick(func() {
							s.StartWorkbenchSession("")
						})

						for _, wb := range wbs {
							wb := wb
							if q != "" && !strings.Contains(strings.ToLower(wb.Title), q) {
								continue
							}
							active := s.sess.activeID == wb.ID
							bg, fg := style.Transparent, theme.Ink2
							if active {
								bg, fg = accent.Container, accent.OnContainer
							}
							ui.Row().Key("c-wbs-" + wb.ID).Style(
								style.Padding(6, 9), style.Radius(9), style.Gap(6), style.Align(style.Center),
								style.Background(bg), style.Hover(style.Background(func() style.Color {
									if active {
										return bg
									}
									return theme.Paper3
								}())), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(wb.Title).Children(func() {
								ui.Text(wb.Title).Style(
									style.FontSize(12), style.FontWeight(func() style.Weight {
										if active {
											return 650
										}
										return 500
									}()), style.TextColor(fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
								)
								ui.Text(wb.UpdatedAt.Format("15:04")).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.NoShrink(true))
							}).OnClick(func() {
								s.switchSession(wb.ID)
								s.consoleSwitchView(cViewChat)
								s.refreshWorkbenchDiff()
							})
						}
					})
				}

				// Divider before regular side chats
				if len(sides) > 0 {
					ui.Box().Style(style.Height(1), style.Margin(4, 6), style.Background(theme.Line))
				}

				for _, side := range sides {
					side := side
					if q != "" && !strings.Contains(strings.ToLower(side.Title), q) {
						continue
					}
					active := s.sess.activeID == side.ID
					bg, fg := style.Transparent, theme.Ink2
					if active {
						bg, fg = accent.Container, accent.OnContainer
					}
					ui.Row().Key("c-side-" + side.ID).Style(
						style.Padding(7, 9), style.Radius(9), style.Gap(6), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(func() style.Color {
							if active {
								return bg
							}
							return theme.Paper3
						}())), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(side.Title).Children(func() {
						ui.Text(side.Title).Style(
							style.FontSize(12.5), style.FontWeight(func() style.Weight {
								if active {
									return 650
								}
								return 500
							}()), style.TextColor(fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
						)
						if side.Unread {
							ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(accent.Primary))
						}
					}).OnClick(func() {
						s.switchSession(side.ID)
						s.consoleSwitchView(cViewChat)
					})
				}
			})
		})
	})
	ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(theme.Line), style.NoShrink(true))
	})
}

// ==================== MODE 2: NATIVE IM CHAT VIEW (WIRED TO LIVE PI-GO) ====================

func (s *Shell) consoleChatView(inSig *ui.Signal[string]) {
	accent := s.consoleAccent()

	ui.Column().Key("c-chat-col").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.Paper)).Children(func() {
		// Conversation scroll area
		ui.ScrollView().Key("c-chat-scroll").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(
				style.MaxWidth(760), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
				style.Padding(22, 24, 24, 24), style.Gap(16),
			).Children(func() {
				if !s.hasVisibleChatMsgs() {
					s.consoleChatEmptyHero()
				} else {
					for _, m := range s.chat.msgs {
						if !s.messageVisible(m) {
							continue
						}
						s.consoleRenderMessage(m)
					}
				}
				if s.chat.running {
					ui.Row().Key("c-chat-busy").Style(style.Gap(8), style.Align(style.Center), style.Padding(4, 2)).Children(func() {
						theme.Mark(4.5, true, ui.Current().Now())
						lbl := s.tr("正在思考并调用工具…", "Thinking and working…")
						if strings.TrimSpace(s.chat.tool) != "" {
							lbl = s.chat.tool
						}
						ui.Text(lbl).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
					})
				}
			})
		})

		// Floating Quiet M3E Composer
		ui.Box().Key("c-comp-outer").Style(
			style.MaxWidth(760), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
			style.Padding(6, 24, 18, 24), style.NoShrink(true),
		).Children(func() {
			ui.Column().Style(style.Gap(8)).Children(func() {
				// Quick starter suggestions above composer when idle
				if !s.chat.running {
					ui.Row().Key("c-chat-sugs").Style(style.Gap(6), style.Wrap(true)).Children(func() {
						for i, sug := range []string{
							s.tr("汇总今天待办与优先项", "Summarize today's priorities"),
							s.tr("打开一个工作台会话做代码评审", "Open a workbench session"),
							s.tr("检查所有项目进展", "Review active projects"),
						} {
							sug := sug
							ui.Box().Key(fmt.Sprintf("csug-%d", i)).Style(
								style.Padding(5, 11), style.Radius(999),
								style.Background(theme.Paper2), style.Hover(style.Background(accent.Container)),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(sug).Children(func() {
								ui.Text(sug).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
							}).OnClick(func() {
								if i == 1 {
									s.StartWorkbenchSession(s.tr("接口与架构评审", "Architecture Review"))
									return
								}
								s.send(sug, "console")
							})
						}
					})
				}

				ui.Row().Key("c-comp-box").Style(
					style.Padding(10, 12, 10, 14), style.Radius(16), style.Gap(10), style.Align(style.End),
					style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Shadow(style.BoxShadow{X: 0, Y: 6, Blur: 22, Spread: -10, Color: style.RGBA(0, 0, 0, 0.10)}),
				).Children(func() {
					ui.TextArea(inSig).Lines(1, 5).Placeholder(
						s.tr("直接说想推进的事，Enter 发送，Shift+Enter 换行…", "Ask anything… Enter to send, Shift+Enter for newline"),
					).OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyEnter && k.Mods == 0 {
							txt := strings.TrimSpace(k.Text())
							if txt != "" {
								k.SetText("")
								s.setStr("console:input", &s.console.inputDraft, "")
								s.send(txt, "console")
							}
							return true
						}
						return false
					}).Style(
						style.Grow(1), style.MinWidth(0), style.FontSize(13.5),
						style.Background(style.Transparent), style.BorderWidth(0), style.Padding(4, 0),
					)

					if s.chat.running {
						ui.Box().Key("c-stop").Style(
							style.Width(32), style.Height(32), style.Radius(16),
							style.Background(theme.TomatoD), style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(s.tr("停止", "Stop")).Children(func() {
							ui.Icon(iconStop).Style(style.FontSize(12), style.TextColor(theme.PureWhite), style.Margin(style.AutoMargin))
						}).OnClick(func() {
							if b := s.backendForSession(s.sess.activeID); b != nil {
								b.Abort()
							}
						})
					} else {
						ui.Box().Key("c-send").Style(
							style.Width(32), style.Height(32), style.Radius(16),
							style.Background(accent.Primary), style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(s.tr("发送", "Send")).Children(func() {
							ui.Icon(iconSend).Style(style.FontSize(15), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
						}).OnClick(func() {
							txt := strings.TrimSpace(s.console.inputDraft)
							if txt == "" {
								return
							}
							s.setStr("console:input", &s.console.inputDraft, "")
							s.send(txt, "console")
						})
					}
				})
			})
		})
	})
}

func (s *Shell) consoleChatEmptyHero() {
	c := ui.Current()
	accent := s.consoleAccent()
	ui.Column().Key("c-empty").Style(
		style.Padding(42, 16, 20, 16), style.Align(style.Center), style.Gap(10),
	).Children(func() {
		ui.Box().Style(style.Width(48), style.Height(48), style.Radius(14), style.Background(theme.Paper2)).Children(func() {
			ui.Box().Style(style.Margin(style.AutoMargin)).Children(func() {
				theme.Mark(9, false, c.Now())
			})
		})
		ui.Text(s.settings.get().EffectiveAgentName()).Style(
			style.Font(theme.Display), style.FontSize(22), style.FontWeight(800),
			style.LetterSpacing(-0.4), style.TextColor(theme.Ink),
		)
		ui.Text(s.tr("原生 Go 桌面控制台 · 与 Agent Lite 轻浮窗共用同一个 pi-go 引擎与本地记忆", "Native Go Console · Unified pi-go runtime & memory with Agent Lite")).Style(
			style.FontSize(13), style.TextColor(theme.Ink2),
		)
		ui.Row().Style(style.Gap(8), style.Margin(10, 0, 0, 0)).Children(func() {
			chip := func(k, lbl string, fn func()) {
				ui.Box().Key(k).Style(
					style.Padding(7, 14), style.Radius(10),
					style.Background(theme.Paper2), style.Hover(style.Background(accent.Container)),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
				}).OnClick(fn)
			}
			chip("ce-wb", s.tr("进入工作台模式", "Open Workbench"), func() {
				if wbs := s.workbenchSessions(); len(wbs) > 0 {
					s.switchSession(wbs[0].ID)
					s.consoleSwitchView(cViewChat)
				} else {
					s.StartWorkbenchSession(s.tr("工作台会话 1", "Workbench 1"))
				}
			})
			chip("ce-proj", s.tr("浏览项目空间", "Browse Projects"), func() { s.consoleSwitchView(cViewProjects) })
			chip("ce-files", s.tr("打开文件空间", "Open File Space"), func() { s.consoleSwitchView(cViewFiles) })
		})
	})
}

func (s *Shell) consoleRenderMessage(m *message) {
	accent := s.consoleAccent()
	switch m.role {
	case roleUser:
		ui.Row().Key(fmt.Sprintf("cm-%d", m.id)).Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
			ui.Box().Style(
				style.MaxWidth(540), style.Padding(10, 14), style.Radius(15),
				style.Background(accent.Container),
			).Children(func() {
				ui.Text(m.text).Style(style.FontSize(13.5), style.LineHeight(1.55), style.TextColor(accent.OnContainer))
			})
		})
	case roleAgent:
		ui.Row().Key(fmt.Sprintf("cm-%d", m.id)).Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Start)).Children(func() {
			ui.Box().Style(style.Width(28), style.Height(28), style.Radius(9), style.Background(accent.Primary), style.NoShrink(true)).Children(func() {
				ui.Icon(iconSpark).Style(style.FontSize(13), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
			})
			ui.Column().Style(
				style.Grow(1), style.MinWidth(0), style.Padding(10, 14), style.Radius(15),
				style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				markdown.View(m.text, s.markdownOpts())
			})
		})
	case roleCard:
		if m.confirm != nil {
			s.consoleConfirmCard(m)
		} else if m.card != nil {
			ui.Box().Key(fmt.Sprintf("cm-%d", m.id)).Style(
				style.Padding(12, 14), style.Radius(14),
				style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Text(m.card.Title).Style(style.FontSize(13), style.FontWeight(700), style.TextColor(theme.Ink))
			})
		}
	case roleNotice:
		fg := theme.Ink2
		if m.isErr {
			fg = theme.TomatoD
		}
		ui.Box().Key(fmt.Sprintf("cm-%d", m.id)).Style(style.Padding(6, 12), style.Radius(10), style.Background(theme.Paper2)).Children(func() {
			ui.Text(m.text).Style(style.FontSize(12), style.TextColor(fg))
		})
	}
}

func (s *Shell) consoleConfirmCard(m *message) {
	cf := m.confirm
	ui.Column().Key(fmt.Sprintf("ccf-%d", m.id)).Style(
		style.Padding(14, 16), style.Radius(14), style.Gap(8),
		style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(theme.WaitBg)).Children(func() {
				ui.Text(s.tr("动作确认 · Slot chat.actionCard", "Action Confirm")).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(theme.WaitFg))
			})
			ui.Text(cf.req.Title).Style(style.FontSize(13.5), style.FontWeight(700), style.TextColor(theme.Ink), style.Grow(1))
		})
		if cf.req.Detail != "" {
			ui.Text(cf.req.Detail).Style(style.FontSize(12.5), style.TextColor(theme.Ink2), style.LineHeight(1.5))
		}
		if cf.state == confirmPending {
			ui.Row().Style(style.Gap(8)).Children(func() {
				s.consolePrimaryBtn("cf-ok", s.tr("允许执行", "Approve"), func() {
					s.answerConfirm(cf, true)
				})
				btnEl(s.tr("拒绝", "Decline"), btnPlain, true).OnClick(func() {
					s.answerConfirm(cf, false)
				})
			})
		} else {
			statusTxt := s.tr("✓ 已允许执行", "✓ Approved")
			if cf.state == confirmNo {
				statusTxt = s.tr("× 已拒绝", "× Declined")
			}
			ui.Text(statusTxt).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink3))
		}
	})
}
