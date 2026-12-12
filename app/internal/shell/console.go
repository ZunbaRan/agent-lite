package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/a2a"
	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/memory"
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

	view             string
	subrailOpen      bool
	subrailQuery     string
	wbExpanded       bool
	addMenuOpen      bool
	hubMenuOpen      bool
	maximized        bool
	normalBounds     rect
	lastModeSwitchAt time.Time
	inputDraft       string
	searchInput      string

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

	// Bucket A: Topbar Feed, X-Ray, Toast, New Workbench modal
	feedOpen     bool
	xrayMode     bool
	toastMsg     string
	toastUntil   time.Time
	toastGen     uint64
	newWBOpen    bool
	newWBName    string
	newWBPurpose string

	// Bucket A: IM Chat Right Drawer (372px, IM Chat only)
	rightDrawerOpen bool
	rightDrawerTab  string // "cites" | "files" | "team"
	focusedCiteIdx  int

	// Bucket A: IM Chat composer attach/mention, reply quote & 2-step Review Modal
	attachMenuOpen  bool
	replyQuoteText  string
	replyQuoteFrom  string
	replyQuoteMsgID int
	reviewConfirmID int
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
		s.console.rightDrawerTab = "cites"
		s.console.focusedCiteIdx = -1
	}
	if s.console.rightDrawerTab == "" {
		s.console.rightDrawerTab = "cites"
	}
	if s.console.wbWorklogFolded == nil {
		s.console.wbWorklogFolded = map[int]bool{}
	}
	if s.console.wbStepOpen == nil {
		s.console.wbStepOpen = map[string]bool{}
	}
}

// isConsoleXray reports whether X-Ray architecture slot highlight mode is active.
func (s *Shell) isConsoleXray() bool {
	return s.console.xrayMode
}

// consoleToast shows a transient toast overlay inside the Console window.
func (s *Shell) consoleToast(msg string) {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	s.ensureConsoleState()
	s.console.toastGen++
	gen := s.console.toastGen
	s.console.toastMsg = msg
	s.console.toastUntil = time.Now().Add(2600 * time.Millisecond)
	s.invalidate()
	if s.panel != nil {
		time.AfterFunc(2650*time.Millisecond, func() {
			s.onMain(func() {
				if s.console.toastGen == gen {
					s.console.toastMsg = ""
					s.invalidate()
				}
			})
		})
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
	s.console.feedOpen = false
	s.console.newWBOpen = false
	s.console.attachMenuOpen = false
	s.console.reviewConfirmID = 0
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
	s.console.feedOpen = false
	s.console.newWBOpen = false
	s.console.attachMenuOpen = false
	s.console.reviewConfirmID = 0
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

	wbID := fmt.Sprintf("wb-%d", now.UnixNano())
	for n := 1; ; n++ {
		dup := false
		for _, r := range s.sess.records {
			if r.ID == wbID {
				dup = true
				break
			}
		}
		if !dup {
			break
		}
		wbID = fmt.Sprintf("wb-%d-%d", now.UnixNano(), n)
	}
	rec := SessionRecord{
		ID:        wbID,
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
	s.console.hubMenuOpen = false
	s.console.feedOpen = false
	s.console.newWBOpen = false
	s.console.attachMenuOpen = false
	s.console.reviewConfirmID = 0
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
	s.console.feedOpen = false
	s.console.newWBOpen = false
	s.console.attachMenuOpen = false
	s.console.reviewConfirmID = 0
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
		if s.console.hubMenuOpen || s.console.addMenuOpen || s.console.wbDetailsOpen ||
			s.console.feedOpen || s.console.newWBOpen || s.console.attachMenuOpen || s.console.reviewConfirmID != 0 {
			s.console.hubMenuOpen = false
			s.console.addMenuOpen = false
			s.console.wbDetailsOpen = false
			s.console.feedOpen = false
			s.console.newWBOpen = false
			s.console.attachMenuOpen = false
			s.console.reviewConfirmID = 0
			s.invalidate()
		}
	})

	inSig := s.strSig("console:input", &s.console.inputDraft)
	searchSig := s.strSig("console:search", &s.console.searchInput)

	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			_ = s.themeSig().Get()
			if s.console.inputDraft != inSig.Peek() {
				inSig.Set(s.console.inputDraft)
			}

			ui.Box().Key("console-root-wrap").Style(
				style.Width(style.Fill), style.Height(style.Fill),
				style.Position(style.Relative), style.Background(theme.Paper),
			).Children(func() {
				ui.Row().Key("console-root").Style(
					style.Width(style.Fill), style.Height(style.Fill),
					style.Background(theme.Paper),
				).Children(func() {
					// Left collapsible Subrail (shown in Chat / Workbench view)
					if s.console.view == cViewChat && s.console.subrailOpen {
						s.consoleSubrail(searchSig)
					}

					// Main stage: Topbar + optional X-Ray banner + View body
					ui.Column().Key("console-stage").Style(
						style.Grow(1), style.MinWidth(0), style.Height(style.Fill),
						style.Background(theme.Paper), style.Position(style.Relative),
					).Children(func() {
						s.consoleTopBar()
						if s.console.xrayMode {
							s.consoleXrayBanner()
						}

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

				// Root-level Modals & Transient Toast Overlay
				if s.console.feedOpen {
					s.consoleFeedModal()
				}
				if s.console.newWBOpen {
					s.consoleNewWorkbenchModal()
				}
				if s.console.reviewConfirmID != 0 {
					s.consoleReviewModal()
				}
				s.consoleToastOverlay()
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

			// Right cluster: 动态 Feed + X-Ray Slot Highlight + IM Right Drawer toggle + Mode 1 轻浮窗 + Skin + Settings
			ui.Row().Key("c-top-right").Style(style.Gap(6), style.Align(style.Center), style.Grow(1), style.Justify(style.End), style.NoShrink(true)).Children(func() {
				// 「动态」 (Feed) button
				feedBg, feedFg := theme.Paper2, theme.Ink2
				if s.console.feedOpen {
					feedBg, feedFg = accent.Container, accent.OnContainer
				}
				feedHasDot := s.consolePendingCount() > 0 || (s.a2aNode != nil && s.a2aNode.Status().OnlinePeers > 0)
				ui.Row().Key("c-feed-btn").Style(
					style.Height(28), style.Padding(0, 10), style.Radius(9), style.Gap(5),
					style.Align(style.Center), style.Background(feedBg),
					style.Hover(style.Background(func() style.Color {
						if s.console.feedOpen {
							return feedBg
						}
						return theme.Paper3
					}())),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("动态", "Feed")).Tooltip(s.tr("团队与工作区实时动态", "Workspace & Team Feed")).Children(func() {
					ui.Icon(lucide.Activity()).Style(style.FontSize(13), style.TextColor(feedFg))
					ui.Text(s.tr("动态", "Feed")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(feedFg), style.SingleLine(true))
					if feedHasDot {
						ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(accent.Primary))
					}
				}).OnClick(func() {
					s.console.feedOpen = !s.console.feedOpen
					s.console.hubMenuOpen = false
					s.console.addMenuOpen = false
					s.console.attachMenuOpen = false
					s.invalidate()
				})

				// X-Ray Slot Highlight toggle (扩展边界透视)
				iconBtn("c-xray-btn", s.tr("扩展边界透视", "X-Ray Slot Highlight"), lucide.ScanEye(), iconStyle{
					size: 28, fg: theme.Ink2, hover: theme.Paper2, iconPx: 14,
					on: accent.Container, onFg: accent.OnContainer, isOn: s.console.xrayMode,
				}).OnClick(func() {
					s.console.xrayMode = !s.console.xrayMode
					if s.console.xrayMode {
						s.consoleToast(s.tr("已开启架构透视 · 虚线标出业务扩展槽位", "X-Ray enabled · extension slots highlighted"))
					} else {
						s.consoleToast(s.tr("已关闭架构透视", "X-Ray disabled"))
					}
					s.invalidate()
				})

				// Right Drawer toggle (IM Chat ONLY — hidden in Workbench & other views)
				if s.console.view == cViewChat && !s.isWorkbenchSessionActive() {
					iconBtn("c-rdrawer-btn", s.tr("展开 / 收起右侧边栏（引用 · 成果 · 动态）", "Toggle Right Drawer"), lucide.PanelRight(), iconStyle{
						size: 28, fg: theme.Ink2, hover: theme.Paper2, iconPx: 15,
						on: accent.Container, onFg: accent.OnContainer, isOn: s.console.rightDrawerOpen,
					}).OnClick(func() {
						s.console.rightDrawerOpen = !s.console.rightDrawerOpen
						s.invalidate()
					})
				}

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
		// Main chat is already highlighted in the left subrail; avoid redundant "主聊天" in topbar.
		if s.isMainSession() {
			return ""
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
			calCnt := ""
			if s.data != nil && s.data.Calendar != nil {
				if n := len(s.data.Calendar.Upcoming(7)); n > 0 {
					calCnt = fmt.Sprint(n)
				}
			}
			row(cViewIdeas, s.tr("点子", "Ideas"), lucide.Lightbulb(), ideasCnt)
			row(cViewTasks, s.tr("任务", "Tasks"), lucide.CircleCheck(), "")
			row(cViewCalendar, s.tr("日程", "Calendar"), lucide.Calendar(), calCnt)
			ui.Box().Key("hub-div").Style(style.Height(1), style.Margin(3, 6), style.Background(theme.Line))
			row(cViewSkills, s.tr("技能", "Skills"), iconSpark, "")
			row(cViewResources, s.tr("资源库", "Artifacts"), lucide.Layers(), "")
		})
	})
}

// ==================== LEFT SUBRAIL (MAIN CHAT + WORKBENCH GROUP + SIDE CHATS) ====================

func (s *Shell) openNewWorkbenchModal() {
	s.console.addMenuOpen = false
	s.console.hubMenuOpen = false
	s.console.feedOpen = false
	s.console.newWBOpen = true
	s.setStr("console:newwb-name", &s.console.newWBName, "")
	s.setStr("console:newwb-purpose", &s.console.newWBPurpose, "")
	s.invalidate()
}

func (s *Shell) consoleMainUnreadCount() int {
	n := 0
	if mainRec := s.mainSession(); mainRec != nil && mainRec.Unread {
		n++
	}
	if s.data != nil && s.data.Inbox != nil {
		if u := s.data.Inbox.UnreadCount(); u > n {
			n = u
		}
	}
	return n
}

func (s *Shell) consoleSubrail(searchSig *ui.Signal[string]) {
	accent := s.consoleAccent()
	inMain := s.isMainSession()
	wbs := s.workbenchSessions()
	sides := s.regularSideSessions()
	rawQ := searchSig.Get()
	s.console.searchInput = rawQ
	q := strings.ToLower(strings.TrimSpace(rawQ))

	// Precompute filtered items & unread counts
	var filteredWBs []SessionRecord
	wbUnread := 0
	for _, wb := range wbs {
		if wb.Unread {
			wbUnread++
		}
		if q == "" || strings.Contains(strings.ToLower(wb.Title), q) {
			filteredWBs = append(filteredWBs, wb)
		}
	}
	var filteredSides []SessionRecord
	for _, side := range sides {
		if q == "" || strings.Contains(strings.ToLower(side.Title), q) {
			filteredSides = append(filteredSides, side)
		}
	}
	mainMatches := q == "" || strings.Contains(strings.ToLower(s.tr("主聊天", "Main Chat")), q)
	mainUnread := s.consoleMainUnreadCount()
	mainShared := false
	if mainRec := s.mainSession(); mainRec != nil && len(normalizedMounts(mainRec)) > 0 {
		mainShared = true
	} else if s.a2aNode != nil && s.a2aNode.Status().OnlinePeers > 0 {
		mainShared = true
	}
	sharedDotColor := theme.Seed(theme.SeedTeal).Primary

	ui.Row().Key("c-subrail-wrap").Style(style.Height(style.Fill), style.NoShrink(true)).Children(func() {
		ui.Column().Key("c-subrail").Style(
			style.Width(consoleSubrailW), style.Height(style.Fill),
			style.Background(theme.Paper2),
			style.Padding(12, 10, 12, 10), style.Gap(8), style.NoShrink(true),
			style.Position(style.Relative),
		).Children(func() {
			// Top row: Search bar (with clear ×) + inline Collapse button
			ui.Row().Key("c-sr-top").Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				ui.Row().Key("c-sr-search").Style(
					style.Grow(1), style.MinWidth(0),
					style.Height(32), style.Padding(0, 8, 0, 10), style.Radius(999), style.Gap(5),
					style.Align(style.Center), style.Background(theme.Elevated),
					style.BorderWidth(1), style.BorderColor(theme.Line),
				).Children(func() {
					ui.Icon(iconSearch).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
					ui.TextInput(searchSig).Placeholder(s.tr("搜索会话或工作台", "Search threads")).Style(
						style.Grow(1), style.MinWidth(0), style.FontSize(12),
						style.Background(style.Transparent), style.BorderWidth(0), style.Padding(0),
					)
					if rawQ != "" {
						ui.Box().Key("c-sr-clear").Style(
							style.Width(18), style.Height(18), style.Radius(9),
							style.Hover(style.Background(theme.Paper2)),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(s.tr("清除搜索", "Clear search")).Children(func() {
							ui.Icon(iconClose).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
						}).OnClick(func() {
							s.setStr("console:search", &s.console.searchInput, "")
							s.invalidate()
						})
					}
				})

				iconBtn("c-sr-collapse", s.tr("收起会话栏", "Collapse Sidebar"), lucide.PanelLeftClose(), iconStyle{
					size: 28, fg: theme.Ink3, hover: theme.Paper3, iconPx: 14,
				}).OnClick(func() {
					s.console.subrailOpen = false
					s.invalidate()
				})
			})

			// Prominent Main Chat Card
			if mainMatches {
				mainBg := style.Transparent
				mainBorder := style.Transparent
				if inMain {
					mainBg = theme.Elevated
					mainBorder = theme.Line
				}
				ui.Row().Key("c-sr-main").Style(
					style.Padding(9, 10), style.Radius(11), style.Gap(8), style.Align(style.Center),
					style.Background(mainBg), style.BorderWidth(1), style.BorderColor(mainBorder),
					style.Hover(style.Background(theme.Elevated)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("主聊天", "Main Chat")).Children(func() {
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
					if mainShared {
						ui.Box().Key("c-sr-main-shared").Style(
							style.Width(6), style.Height(6), style.Radius(3),
							style.Background(sharedDotColor), style.NoShrink(true),
						).Tooltip(s.tr("已关联团队/项目上下文", "Shared / project linked"))
					}
					if mainUnread > 0 {
						ui.Box().Key("c-sr-main-unread").Style(
							style.Padding(1, 6), style.Radius(999),
							style.Background(accent.Container), style.NoShrink(true),
						).Children(func() {
							ui.Text(fmt.Sprint(mainUnread)).Style(style.FontSize(10.5), style.FontWeight(700), style.TextColor(accent.OnContainer))
						})
					}
				}).OnClick(func() {
					s.switchSession(mainSessionID)
					s.consoleSwitchView(cViewChat)
				})
			}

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
						s.openNewWorkbenchModal()
					})
				})
			}

			// Scrollable Workbench Group + Side Chats (or empty search result)
			ui.ScrollView().Key("c-sr-list").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
				ui.Column().Style(style.Gap(4)).Children(func() {
					if q != "" && !mainMatches && len(filteredWBs) == 0 && len(filteredSides) == 0 {
						ui.Column().Key("c-sr-empty").Style(
							style.Padding(20, 12), style.Radius(12), style.Gap(8),
							style.Align(style.Center), style.Background(theme.Elevated),
							style.BorderWidth(1), style.BorderColor(theme.Line),
						).Children(func() {
							ui.Icon(iconSearch).Style(style.FontSize(16), style.TextColor(theme.Ink3))
							ui.Text(fmt.Sprintf(s.tr("未找到匹配「%s」的会话", "No threads matching %q"), strings.TrimSpace(rawQ))).Style(
								style.FontSize(12), style.TextColor(theme.Ink2),
							)
							ui.Box().Key("c-sr-empty-clear").Style(
								style.Padding(4, 10), style.Radius(8), style.Background(theme.Paper2),
								style.Hover(style.Background(accent.Container)), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(s.tr("清除搜索条件", "Reset search")).Children(func() {
								ui.Text(s.tr("清除搜索条件", "Reset search")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary))
							}).OnClick(func() {
								s.setStr("console:search", &s.console.searchInput, "")
								s.invalidate()
							})
						})
						return
					}

					// Flat unboxed Workbench Group (icon stays soft Slate when selected!)
					if q == "" || len(filteredWBs) > 0 {
						ui.Row().Key("c-wb-hd").Style(
							style.Padding(7, 8), style.Radius(10), style.Gap(7), style.Align(style.Center),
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
							if wbUnread > 0 {
								ui.Box().Key("c-wb-unread").Style(
									style.Padding(1, 6), style.Radius(999),
									style.Background(accent.Container), style.NoShrink(true),
								).Children(func() {
									ui.Text(fmt.Sprint(wbUnread)).Style(style.FontSize(10.5), style.FontWeight(700), style.TextColor(accent.OnContainer))
								})
							}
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
								if q == "" {
									ui.Row().Key("c-wb-new").Style(
										style.Padding(5, 8), style.Radius(8), style.Gap(5), style.Align(style.Center),
										style.Hover(style.Background(theme.Paper3)), style.Cursor(style.CursorPointer),
									).Role(ui.RoleButton).Label(s.tr("新建工作台会话", "New Workbench Session")).Children(func() {
										ui.Icon(iconPlus).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
										ui.Text(s.tr("新会话", "New thread")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
									}).OnClick(func() {
										s.openNewWorkbenchModal()
									})
								}

								for _, wb := range filteredWBs {
									wb := wb
									active := s.sess.activeID == wb.ID
									bg, fg := style.Transparent, theme.Ink2
									if active {
										bg, fg = accent.Container, accent.OnContainer
									}
									wbShared := len(normalizedMounts(&wb)) > 0
									ui.Row().Key("c-wbs-"+wb.ID).Style(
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
										if wbShared {
											ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(sharedDotColor), style.NoShrink(true))
										}
										if wb.Unread {
											ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(accent.Primary), style.NoShrink(true))
										}
										ui.Text(wb.UpdatedAt.Format("15:04")).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.NoShrink(true))
									}).OnClick(func() {
										s.switchSession(wb.ID)
										s.consoleSwitchView(cViewChat)
										s.refreshWorkbenchDiff()
									})
								}
							})
						}
					}

					// Divider before regular side chats
					if len(filteredSides) > 0 {
						ui.Box().Style(style.Height(1), style.Margin(4, 6), style.Background(theme.Line))
					}

					for _, side := range filteredSides {
						side := side
						active := s.sess.activeID == side.ID
						bg, fg := style.Transparent, theme.Ink2
						if active {
							bg, fg = accent.Container, accent.OnContainer
						}
						sideShared := len(normalizedMounts(&side)) > 0
						ui.Row().Key("c-side-"+side.ID).Style(
							style.Padding(5, 6, 5, 9), style.Radius(9), style.Gap(5), style.Align(style.Center),
							style.Background(bg), style.Hover(style.Background(func() style.Color {
								if active {
									return bg
								}
								return theme.Paper3
							}())),
						).Children(func() {
							// Clickable body switches to this side chat (sibling to delete button)
							ui.Row().Key("c-side-open-"+side.ID).Style(
								style.Grow(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center),
								style.Padding(2, 0), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(side.Title).Children(func() {
								ui.Text(side.Title).Style(
									style.FontSize(12.5), style.FontWeight(func() style.Weight {
										if active {
											return 650
										}
										return 500
									}()), style.TextColor(fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
								)
								if sideShared {
									ui.Box().Key("c-side-shared-"+side.ID).Style(
										style.Width(6), style.Height(6), style.Radius(3),
										style.Background(sharedDotColor), style.NoShrink(true),
									).Tooltip(s.tr("已关联项目空间", "Linked to project"))
								}
								if side.Unread {
									ui.Box().Key("c-side-unread-"+side.ID).Style(
										style.Padding(0, 5), style.Radius(999),
										style.Background(accent.Primary), style.NoShrink(true),
									).Children(func() {
										ui.Text("1").Style(style.FontSize(10), style.FontWeight(700), style.TextColor(accent.OnPrimary))
									})
								}
							}).OnClick(func() {
								s.switchSession(side.ID)
								s.consoleSwitchView(cViewChat)
							})

							// Inline delete action
							ui.Box().Key("c-side-del-"+side.ID).Style(
								style.Width(20), style.Height(20), style.Radius(6),
								style.Hover(style.Background(theme.Paper2)),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("删除会话 %s", "Delete chat %s"), side.Title)).Tooltip(s.tr("删除此会话", "Delete side chat")).Children(func() {
								ui.Icon(iconTrash).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
							}).OnClick(func() {
								s.deleteSideChat(side.ID)
								s.consoleToast(s.tr("已删除会话", "Side chat deleted"))
							})
						})
					}
				})
			})
		})
		ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(theme.Line), style.NoShrink(true))
	})
}

// ==================== MODE 2: NATIVE IM CHAT VIEW (WIRED TO LIVE PI-GO) ====================

func (s *Shell) consoleSendIM(raw string) {
	txt := strings.TrimSpace(raw)
	if txt == "" {
		return
	}
	if q := strings.TrimSpace(s.console.replyQuoteText); q != "" {
		from := strings.TrimSpace(s.console.replyQuoteFrom)
		if from != "" {
			txt = fmt.Sprintf("> 回复 %s：%s\n\n%s", from, q, txt)
		} else {
			txt = fmt.Sprintf("> 回复：%s\n\n%s", q, txt)
		}
		s.console.replyQuoteText = ""
		s.console.replyQuoteFrom = ""
		s.console.replyQuoteMsgID = 0
	}
	s.console.attachMenuOpen = false
	s.setStr("console:input", &s.console.inputDraft, "")
	s.send(txt, "console")
}

func (s *Shell) consoleInsertMention(ref, toast string) {
	cur := s.console.inputDraft
	if cur != "" && !strings.HasSuffix(cur, " ") && !strings.HasSuffix(cur, "\n") {
		cur += " "
	}
	cur += ref + " "
	s.setStr("console:input", &s.console.inputDraft, cur)
	s.console.attachMenuOpen = false
	s.consoleToast(toast)
}

func (s *Shell) consoleChatView(inSig *ui.Signal[string]) {
	accent := s.consoleAccent()
	activeRec := s.activeSession()
	mounts := normalizedMounts(activeRec)
	var pendingA2A []apps.InboxItem
	if s.data != nil && s.data.Inbox != nil {
		pendingA2A = s.data.Inbox.List(apps.InboxA2A, apps.InboxPending)
	}

	ui.Row().Key("c-chat-split").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.Paper)).Children(func() {
		// Left: IM Main Chat Column
		ui.Column().Key("c-chat-col").Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(theme.Paper)).Children(func() {
			// Saved / Linked Project strip when active session has mounted projects
			if len(mounts) > 0 {
				ui.Row().Key("c-linked-strip").Style(
					style.Padding(8, 24), style.Gap(8), style.Align(style.Center),
					style.Background(theme.Paper2), style.NoShrink(true),
				).Children(func() {
					ui.Text(s.tr("✓ 已关联项目", "✓ Linked Projects")).Style(
						style.FontSize(11.5), style.FontWeight(650), style.TextColor(accent.Primary), style.NoShrink(true),
					)
					ui.Row().Style(style.Gap(6), style.Wrap(true), style.Grow(1), style.MinWidth(0)).Children(func() {
						for _, pid := range mounts {
							pid := pid
							label := pid
							if s.mem != nil {
								if p, err := s.mem.GetProject(pid); err == nil && strings.TrimSpace(p.Title) != "" {
									label = p.Title
								}
							}
							ui.Row().Key("c-lp-"+pid).Style(
								style.Padding(3, 10), style.Radius(999), style.Gap(5), style.Align(style.Center),
								style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
								style.Hover(style.Background(accent.Container)),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(label).Children(func() {
								ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(accent.Primary))
								ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
							}).OnClick(func() {
								s.console.activeProjectID = pid
								s.consoleSwitchView(cViewProjectDetail)
							})
						}
					})
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
			}

			// Conversation scroll area
			ui.ScrollView().Key("c-chat-scroll").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				ui.Column().Style(
					style.MaxWidth(760), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
					style.Padding(20, 24, 24, 24), style.Gap(16),
				).Children(func() {
					if !s.hasVisibleChatMsgs() && len(pendingA2A) == 0 {
						s.consoleChatEmptyHero()
					} else {
						// Time divider for active thread cluster
						tsLabel := s.tr("今天", "Today")
						if activeRec != nil && !activeRec.UpdatedAt.IsZero() {
							tsLabel = s.tr("今天", "Today") + " · " + activeRec.UpdatedAt.Format("15:04")
						}
						s.consoleTimeDivider("c-time-top", tsLabel)

						lastTurn := -1
						for _, m := range s.chat.msgs {
							if !s.messageVisible(m) {
								continue
							}
							if lastTurn >= 0 && m.turn > 0 && m.turn != lastTurn && m.role == roleUser {
								s.consoleTimeDivider(fmt.Sprintf("c-time-t%d", m.turn), fmt.Sprintf(s.tr("第 %d 轮对话", "Turn %d"), m.turn))
							}
							if m.turn > 0 {
								lastTurn = m.turn
							}
							s.consoleRenderMessage(m)
						}

						// Pending A2A Collaboration Cards inline in IM Chat (synced to s.data.Inbox)
						if len(pendingA2A) > 0 {
							limit := min(2, len(pendingA2A))
							for i := 0; i < limit; i++ {
								s.consoleA2ACard(pendingA2A[i])
							}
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
					// Inline Attach / Mention popover (projects + workspace files)
					if s.console.attachMenuOpen {
						s.consoleAttachPopover()
					}

					// Collapsible Reply Quote Bar
					if strings.TrimSpace(s.console.replyQuoteText) != "" {
						ui.Row().Key("c-reply-bar").Style(
							style.Padding(7, 10, 7, 12), style.Radius(11), style.Gap(8), style.Align(style.Center),
							style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
						).Children(func() {
							ui.Icon(lucide.Reply()).Style(style.FontSize(13), style.TextColor(accent.Primary), style.NoShrink(true))
							prefix := s.tr("回复：", "Replying: ")
							if s.console.replyQuoteFrom != "" {
								prefix = fmt.Sprintf(s.tr("回复 %s：", "Replying to %s: "), s.console.replyQuoteFrom)
							}
							ui.Text(prefix+s.console.replyQuoteText).Style(
								style.FontSize(12), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
							)
							ui.Box().Key("c-reply-clear").Style(
								style.Width(20), style.Height(20), style.Radius(6),
								style.Hover(style.Background(theme.Paper3)), style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(s.tr("取消引用回复", "Clear reply quote")).Children(func() {
								ui.Icon(iconClose).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
							}).OnClick(func() {
								s.console.replyQuoteText = ""
								s.console.replyQuoteFrom = ""
								s.console.replyQuoteMsgID = 0
								s.invalidate()
							})
						})
					}

					// Quick starter suggestions above composer when idle
					if !s.chat.running && !s.console.attachMenuOpen {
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
										s.openNewWorkbenchModal()
										return
									}
									s.consoleSendIM(sug)
								})
							}
						})
					}

					ui.Row().Key("c-comp-box").Style(
						style.Padding(10, 12, 10, 10), style.Radius(16), style.Gap(8), style.Align(style.End),
						style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
						style.Shadow(style.BoxShadow{X: 0, Y: 6, Blur: 22, Spread: -10, Color: style.RGBA(0, 0, 0, 0.10)}),
					).Children(func() {
						// Left '+' attach / @mention button
						iconBtn("c-comp-attach", s.tr("引用项目或工作区文件", "Attach project or workspace file"), iconPlus, iconStyle{
							size: 30, fg: theme.Ink2, hover: theme.Paper2, iconPx: 15,
							on: accent.Container, onFg: accent.OnContainer, isOn: s.console.attachMenuOpen,
						}).OnClick(func() {
							s.console.attachMenuOpen = !s.console.attachMenuOpen
							s.console.hubMenuOpen = false
							s.console.addMenuOpen = false
							s.invalidate()
						})

						ui.TextArea(inSig).Lines(1, 5).Placeholder(
							s.tr("直接说想推进的事，Enter 发送，Shift+Enter 换行…", "Ask anything… Enter to send, Shift+Enter for newline"),
						).OnChange(func() {
							s.console.inputDraft = inSig.Peek()
						}).OnTextKey(func(k ui.TextKey) bool {
							if k.Key == ui.KeyEnter && k.Mods == 0 {
								txt := strings.TrimSpace(k.Text())
								if txt != "" {
									k.SetText("")
									s.consoleSendIM(txt)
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
								txt := strings.TrimSpace(inSig.Peek())
								if txt == "" {
									txt = strings.TrimSpace(s.console.inputDraft)
								}
								if txt == "" {
									return
								}
								s.consoleSendIM(txt)
							})
						}
					})
				})
			})
		})

		// Right Collapsible Drawer (372px, IM Chat ONLY)
		if s.console.rightDrawerOpen {
			ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(theme.Line), style.NoShrink(true))
			s.consoleRightDrawer()
		}
	})
}

func (s *Shell) consoleTimeDivider(key, label string) {
	ui.Row().Key(key).Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Center), style.Padding(2, 0)).Children(func() {
		ui.Box().Style(style.Grow(1), style.Height(1), style.Background(theme.Line))
		ui.Box().Style(style.Padding(2, 10), style.Radius(999), style.Background(theme.Paper2)).Children(func() {
			ui.Text(label).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3), style.SingleLine(true))
		})
		ui.Box().Style(style.Grow(1), style.Height(1), style.Background(theme.Line))
	})
}

func (s *Shell) consoleAttachPopover() {
	accent := s.consoleAccent()
	var projects []memory.ProjectMeta
	if s.mem != nil {
		projects = s.mem.ListProjects(false)
	}
	wsFiles := s.consoleSampleWorkspaceFiles(6)

	ui.Column().Key("c-attach-pop").Style(
		style.Padding(10, 12), style.Radius(14), style.Gap(8),
		style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
		style.Shadow(style.BoxShadow{X: 0, Y: 10, Blur: 26, Spread: -8, Color: style.RGBA(0, 0, 0, 0.14)}),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Icon(lucide.AtSign()).Style(style.FontSize(13), style.TextColor(accent.Primary))
			ui.Text(s.tr("快速引用项目或工作区文件", "Insert @project or workspace file")).Style(
				style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink), style.Grow(1),
			)
			ui.Box().Key("c-attach-close").Style(
				style.Width(20), style.Height(20), style.Radius(6),
				style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("关闭引用菜单", "Close attach menu")).Children(func() {
				ui.Icon(iconClose).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
			}).OnClick(func() {
				s.console.attachMenuOpen = false
				s.invalidate()
			})
		})

		if len(projects) > 0 {
			ui.Text(s.tr("项目空间", "Projects")).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3))
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				limit := min(5, len(projects))
				for i := 0; i < limit; i++ {
					p := projects[i]
					lbl := "@" + p.Title
					ui.Row().Key("c-att-p-"+p.ID).Style(
						style.Padding(4, 10), style.Radius(9), style.Gap(5), style.Align(style.Center),
						style.Background(theme.Paper2), style.Hover(style.Background(accent.Container)),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(lbl).Children(func() {
						ui.Icon(lucide.Folder()).Style(style.FontSize(11.5), style.TextColor(accent.Primary))
						ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					}).OnClick(func() {
						s.consoleInsertMention("@"+p.ID, fmt.Sprintf(s.tr("已引用项目 %s", "Inserted project %s"), p.Title))
					})
				}
			})
		}

		if len(wsFiles) > 0 {
			ui.Text(s.tr("工作区文件", "Workspace Files")).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3))
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for i, rel := range wsFiles {
					rel := rel
					base := filepath.Base(rel)
					ui.Row().Key(fmt.Sprintf("c-att-f-%d", i)).Style(
						style.Padding(4, 10), style.Radius(9), style.Gap(5), style.Align(style.Center),
						style.Background(theme.Paper2), style.Hover(style.Background(accent.Container)),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(base).Children(func() {
						ui.Icon(lucide.FileText()).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
						ui.Text(base).Style(style.FontSize(11.5), style.TextColor(theme.Ink), style.SingleLine(true))
					}).OnClick(func() {
						s.consoleInsertMention("@"+rel, fmt.Sprintf(s.tr("已引用文件 %s", "Inserted file %s"), base))
					})
				}
			})
		}

		if len(projects) == 0 && len(wsFiles) == 0 {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(s.tr("当前工作区暂无可引用项目或文件", "No projects or files available yet")).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Grow(1))
				ui.Box().Key("c-att-files").Style(
					style.Padding(4, 10), style.Radius(8), style.Background(theme.Paper2),
					style.Hover(style.Background(accent.Container)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("前往文件空间", "Open File Space")).Children(func() {
					ui.Text(s.tr("前往文件空间", "Open File Space")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary))
				}).OnClick(func() {
					s.consoleSwitchView(cViewFiles)
				})
			})
		}
	})
}

func (s *Shell) consoleSampleWorkspaceFiles(limit int) []string {
	if s.mem == nil || strings.TrimSpace(s.mem.Root()) == "" {
		return nil
	}
	root := s.mem.Root()
	var out []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "sessions" || name == "bg_artifacts" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		out = append(out, filepath.ToSlash(rel))
		if len(out) >= limit {
			return filepath.SkipAll
		}
		return nil
	})
	return out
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
					s.openNewWorkbenchModal()
				}
			})
			chip("ce-proj", s.tr("浏览项目空间", "Browse Projects"), func() { s.consoleSwitchView(cViewProjects) })
			chip("ce-files", s.tr("打开文件空间", "Open File Space"), func() { s.consoleSwitchView(cViewFiles) })
		})
	})
}

func splitConsoleUserQuote(text string) (quote, body string) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "> 回复") && !strings.HasPrefix(trimmed, "> Reply") {
		return "", text
	}
	parts := strings.SplitN(trimmed, "\n", 2)
	q := strings.TrimSpace(strings.TrimPrefix(parts[0], ">"))
	if len(parts) < 2 {
		return q, ""
	}
	return q, strings.TrimSpace(parts[1])
}

func consoleExcerpt(text string, maxRunes int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	rs := []rune(clean)
	if len(rs) <= maxRunes {
		return clean
	}
	return string(rs[:maxRunes]) + "…"
}

func (s *Shell) consoleRenderMessage(m *message) {
	accent := s.consoleAccent()
	switch m.role {
	case roleUser:
		quote, body := splitConsoleUserQuote(m.text)
		ui.Row().Key(fmt.Sprintf("cm-%d", m.id)).Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
			ui.Column().Style(
				style.MaxWidth(540), style.Padding(10, 14), style.Radius(15), style.Gap(6),
				style.Background(accent.Container),
			).Children(func() {
				if quote != "" {
					ui.Row().Key(fmt.Sprintf("cmq-%d", m.id)).Style(
						style.Padding(5, 8), style.Radius(9), style.Gap(6), style.Align(style.Center),
						style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Icon(lucide.Reply()).Style(style.FontSize(11.5), style.TextColor(accent.Primary), style.NoShrink(true))
						ui.Text(quote).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
					})
				}
				if body != "" {
					ui.Text(body).Style(style.FontSize(13.5), style.LineHeight(1.55), style.TextColor(accent.OnContainer))
				}
			})
		})
	case roleAgent:
		citesCount := len(s.consoleCollectCitations())
		ui.Row().Key(fmt.Sprintf("cm-%d", m.id)).Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Start)).Children(func() {
			ui.Box().Style(style.Width(28), style.Height(28), style.Radius(9), style.Background(accent.Primary), style.NoShrink(true)).Children(func() {
				ui.Icon(iconSpark).Style(style.FontSize(13), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(6)).Children(func() {
				ui.Column().Style(
					style.Width(style.Fill), style.Padding(10, 14), style.Radius(15),
					style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
				).Children(func() {
					markdown.View(m.text, s.markdownOpts())
				})

				// Quiet M3E Message Action Bar: 引用回复 / 复制 / 引用依据
				ui.Row().Key(fmt.Sprintf("c-msg-acts-%d", m.id)).Style(style.Gap(6), style.Align(style.Center), style.Padding(0, 2)).Children(func() {
					actBtn := func(key, lbl string, ico *ui.SVG, fn func()) {
						ui.Row().Key(key).Style(
							style.Padding(3, 8), style.Radius(8), style.Gap(4), style.Align(style.Center),
							style.Background(theme.Paper2), style.Hover(style.Background(accent.Container)),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(lbl).Children(func() {
							ui.Icon(ico).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
							ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(550), style.TextColor(theme.Ink2), style.SingleLine(true))
						}).OnClick(fn)
					}

					actBtn(fmt.Sprintf("c-act-reply-%d", m.id), s.tr("引用回复", "Reply"), lucide.Reply(), func() {
						s.console.replyQuoteMsgID = m.id
						s.console.replyQuoteFrom = s.settings.get().EffectiveAgentName()
						s.console.replyQuoteText = consoleExcerpt(m.text, 72)
						s.consoleToast(s.tr("已引用该消息，可在输入框直接回复", "Quote attached to composer"))
					})

					actBtn(fmt.Sprintf("c-act-copy-%d", m.id), s.tr("复制", "Copy"), iconCopy, func() {
						s.copyText(m.text)
						s.consoleToast(s.tr("已复制到剪贴板", "Copied to clipboard"))
					})

					citeLbl := s.tr("引用依据", "Citations")
					if citesCount > 0 {
						citeLbl = fmt.Sprintf(s.tr("引用依据 (%d)", "Citations (%d)"), citesCount)
					}
					actBtn(fmt.Sprintf("c-act-cites-%d", m.id), citeLbl, lucide.BookOpen(), func() {
						s.console.rightDrawerOpen = true
						s.console.rightDrawerTab = "cites"
						s.console.focusedCiteIdx = 0
						s.invalidate()
					})
				})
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

// ==================== SLOT: chat.actionCard (CONFIRM + 2-STEP REVIEW + A2A) ====================

func (s *Shell) consoleConfirmCard(m *message) {
	cf := m.confirm
	accent := s.consoleAccent()
	xray := s.isConsoleXray()

	borderCol := theme.Line
	borderW := float32(1)
	borderSty := style.Solid
	if xray {
		borderCol = accent.Primary
		borderW = 1.5
		borderSty = style.Dashed
	}

	ui.Row().Key(fmt.Sprintf("ccf-%d", m.id)).Style(
		style.Width(style.Fill), style.Padding(12, 14), style.Radius(14), style.Gap(12), style.Align(style.Center),
		style.Background(theme.Elevated), style.BorderWidth(borderW), style.BorderStyle(borderSty), style.BorderColor(borderCol),
	).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(theme.WaitBg)).Children(func() {
					ui.Text(s.tr("动作确认", "Action Confirm")).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(theme.WaitFg))
				})
				if xray {
					ui.Box().Style(style.Padding(2, 7), style.Radius(6), style.Background(accent.Container)).Children(func() {
						ui.Text("Slot: chat.actionCard").Style(style.FontSize(10.5), style.FontWeight(700), style.TextColor(accent.OnContainer))
					})
				}
				ui.Text(cf.req.Title).Style(style.FontSize(13), style.FontWeight(700), style.TextColor(theme.Ink), style.SingleLine(true))
			})
			detail := strings.TrimSpace(cf.req.Detail)
			if detail == "" && len(cf.req.Items) > 0 {
				detail = strings.Join(cf.req.Items, " · ")
			}
			if detail != "" {
				ui.Text(consoleExcerpt(detail, 96)).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.SingleLine(true))
			}
		})

		if cf.state == confirmPending {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				ui.Box().Key(fmt.Sprintf("cf-no-%d", m.id)).Style(
					style.Padding(6, 12), style.Radius(10), style.Background(theme.Paper2),
					style.Hover(style.Background(theme.Paper3)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("暂不", "Later")).Children(func() {
					ui.Text(s.tr("暂不", "Later")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true))
				}).OnClick(func() {
					s.answerConfirm(cf, false)
					s.consoleToast(s.tr("已暂不执行该动作", "Action skipped"))
				})

				s.consolePrimaryBtn(fmt.Sprintf("cf-review-%d", m.id), s.tr("审阅并发送", "Review & Send"), func() {
					s.console.reviewConfirmID = m.id
					s.invalidate()
				})
			})
		} else {
			statusTxt := s.tr("✓ 已允许执行", "✓ Approved")
			statusFg := accent.Primary
			if cf.state == confirmNo {
				statusTxt = s.tr("× 已暂不执行", "× Skipped")
				statusFg = theme.Ink3
			}
			ui.Text(statusTxt).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(statusFg), style.NoShrink(true))
		}
	})
}

func (s *Shell) consoleA2ACard(it apps.InboxItem) {
	accent := s.consoleAccent()
	xray := s.isConsoleXray()

	borderCol := theme.Line
	borderW := float32(1)
	borderSty := style.Solid
	if xray {
		borderCol = accent.Primary
		borderW = 1.5
		borderSty = style.Dashed
	}

	sender := strings.TrimSpace(it.FromName)
	if sender == "" {
		sender = strings.TrimSpace(it.Source)
	}
	if sender == "" {
		sender = s.tr("同事 Agent", "Peer Agent")
	}

	ui.Row().Key("c-a2a-"+it.ID).Style(
		style.Width(style.Fill), style.Padding(12, 14), style.Radius(14), style.Gap(12), style.Align(style.Center),
		style.Background(theme.Elevated), style.BorderWidth(borderW), style.BorderStyle(borderSty), style.BorderColor(borderCol),
	).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(accent.Container)).Children(func() {
					ui.Text(s.tr("跨人协作 · A2A", "A2A Collab")).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(accent.OnContainer))
				})
				if xray {
					ui.Box().Style(style.Padding(2, 7), style.Radius(6), style.Background(theme.Paper2)).Children(func() {
						ui.Text("chat.actionCard").Style(style.FontSize(10.5), style.FontWeight(700), style.TextColor(accent.Primary))
					})
				}
				ui.Text(sender).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink3), style.SingleLine(true))
			})
			ui.Text(it.Title).Style(style.FontSize(13), style.FontWeight(700), style.TextColor(theme.Ink), style.SingleLine(true))
			if it.Body != "" {
				ui.Text(consoleExcerpt(it.Body, 96)).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.SingleLine(true))
			}
		})

		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			ui.Box().Key("c-a2a-sum-"+it.ID).Style(
				style.Padding(6, 11), style.Radius(10), style.Background(theme.Paper2),
				style.Hover(style.Background(theme.Paper3)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("仅给摘要", "Summary Only")).Children(func() {
				ui.Text(s.tr("仅给摘要", "Summary Only")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
			}).OnClick(func() {
				if s.data != nil && s.data.Inbox != nil {
					_, _ = s.data.Inbox.SetStatus(it.ID, apps.InboxDone, s.tr("仅给摘要（未共享原文件）", "Summary only"))
					s.data.Inbox.RecordReply(it.ThreadID, it.ExternalID, s.tr("已仅回复摘要信息", "Sent summary only"))
				}
				s.consoleToast(s.tr("已按「仅给摘要」处理协作请求", "Responded with summary only"))
			})

			s.consolePrimaryBtn("c-a2a-ro-"+it.ID, s.tr("批准只读", "Approve Read-Only"), func() {
				if s.data != nil && s.data.Inbox != nil {
					_, _ = s.data.Inbox.SetStatus(it.ID, apps.InboxDone, s.tr("批准只读访问", "Read-only access approved"))
					s.data.Inbox.RecordReply(it.ThreadID, it.ExternalID, s.tr("已批准只读协作权限", "Approved read-only access"))
				}
				s.consoleToast(s.tr("已批准只读权限并同步收件箱", "Read-only access approved"))
			})
		})
	})
}

func (s *Shell) consoleReviewModal() {
	var targetMsg *message
	for _, m := range s.chat.msgs {
		if m.id == s.console.reviewConfirmID && m.confirm != nil {
			targetMsg = m
			break
		}
	}
	if targetMsg == nil || targetMsg.confirm == nil {
		s.console.reviewConfirmID = 0
		return
	}
	cf := targetMsg.confirm
	accent := s.consoleAccent()

	closeModal := func() {
		s.console.reviewConfirmID = 0
		s.invalidate()
	}

	ui.Box().Key("c-review-scrim").Style(
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
		style.Background(style.RGBA(0, 0, 0, 0.24)), style.ZIndex(55),
		style.Align(style.Center), style.Justify(style.Center),
	).Children(func() {
		ui.Column().Key("c-review-card").Style(
			style.Width(480), style.MaxWidth(520), style.Padding(20, 22), style.Radius(16), style.Gap(14),
			style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 40, Spread: -10, Color: style.RGBA(0, 0, 0, 0.24)}),
		).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Box().Style(style.Width(28), style.Height(28), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
					ui.Icon(lucide.ShieldCheck()).Style(style.FontSize(14), style.TextColor(accent.Primary), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(s.tr("动作审阅与二次确认", "Review & Confirm Action")).Style(style.FontSize(15), style.FontWeight(750), style.TextColor(theme.Ink))
					ui.Text("Slot: chat.actionCard").Style(style.FontSize(11), style.TextColor(theme.Ink3))
				})
				iconBtn("c-rev-x", s.tr("关闭审阅弹窗", "Close review modal"), iconClose, iconStyle{
					size: 26, fg: theme.Ink3, hover: theme.Paper2, iconPx: 14,
				}).OnClick(closeModal)
			})

			ui.Column().Style(
				style.Padding(12, 14), style.Radius(12), style.Gap(8),
				style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				verb := strings.TrimSpace(cf.req.Verb)
				if verb == "" {
					verb = s.tr("执行受控动作", "Execute Action")
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(s.tr("目标操作", "Action")).Style(style.FontSize(11.5), style.FontWeight(650), style.TextColor(theme.Ink3), style.NoShrink(true))
					ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(accent.Container)).Children(func() {
						ui.Text(verb).Style(style.FontSize(11.5), style.FontWeight(700), style.TextColor(accent.OnContainer))
					})
				})
				ui.Text(cf.req.Title).Style(style.FontSize(13.5), style.FontWeight(700), style.TextColor(theme.Ink))
				if strings.TrimSpace(cf.req.Detail) != "" {
					ui.Text(cf.req.Detail).Style(style.FontSize(12.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
				}
				if len(cf.req.Items) > 0 {
					ui.Column().Style(style.Gap(4), style.Padding(4, 0, 0, 0)).Children(func() {
						for i, it := range cf.req.Items {
							ui.Text(fmt.Sprintf("• %s", it)).Key(fmt.Sprintf("c-rev-it-%d", i)).Style(
								style.FontSize(12), style.TextColor(theme.Ink2),
							)
						}
					})
				}
			})

			ui.Text(s.tr("确认后将立即由本地 Agent Lite 执行并写入执行轨迹。", "Once confirmed, Agent Lite executes this action locally and records an audit entry.")).Style(
				style.FontSize(11.5), style.TextColor(theme.Ink3),
			)

			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Align(style.Center)).Children(func() {
				ui.Box().Key("c-rev-cancel").Style(
					style.Padding(7, 13), style.Radius(10), style.Background(theme.Paper2),
					style.Hover(style.Background(theme.Paper3)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("取消", "Cancel")).Children(func() {
					ui.Text(s.tr("取消", "Cancel")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2))
				}).OnClick(closeModal)

				ui.Box().Key("c-rev-decline").Style(
					style.Padding(7, 13), style.Radius(10), style.Background(theme.Paper2),
					style.Hover(style.Background(theme.Paper3)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("拒绝执行", "Decline")).Children(func() {
					ui.Text(s.tr("拒绝执行", "Decline")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.TomatoD))
				}).OnClick(func() {
					s.answerConfirm(cf, false)
					s.console.reviewConfirmID = 0
					s.consoleToast(s.tr("已拒绝该动作", "Action declined"))
				})

				s.consolePrimaryBtn("c-rev-confirm", s.tr("确认并执行", "Confirm & Execute"), func() {
					s.answerConfirm(cf, true)
					s.console.reviewConfirmID = 0
					s.consoleToast(s.tr("✓ 已确认并允许执行", "✓ Action approved"))
				})
			})
		})
	})
}

// ==================== IM RIGHT DRAWER (372px, IM CHAT ONLY) ====================

type consoleCiteItem struct {
	Title       string
	Subtitle    string
	Excerpt     string
	ProjectID   string
	ProjectName string
	Kind        string // "receipt" | "source"
}

func (s *Shell) consoleCollectCitations() []consoleCiteItem {
	var out []consoleCiteItem
	if s.mem == nil {
		return out
	}

	// 1. Live CTX-05 context receipts
	for _, r := range s.mem.RecentContextReceipts(10) {
		title := strings.TrimSpace(r.PromptPreview)
		if title == "" {
			title = s.tr("上下文装配回执", "Context Assembly Receipt")
		}
		var parts []string
		if len(r.MountedProjects) > 0 {
			parts = append(parts, s.tr("挂载项目: ", "Mounted: ")+strings.Join(r.MountedProjects, ", "))
		}
		if len(r.AutoRecallSources) > 0 {
			parts = append(parts, s.tr("自动召回: ", "Recall: ")+strings.Join(r.AutoRecallSources, ", "))
		}
		if len(r.ActiveRules) > 0 {
			parts = append(parts, fmt.Sprintf(s.tr("生效规则 %d 条", "%d active rules"), len(r.ActiveRules)))
		}
		if r.PassiveProjectHit != "" {
			parts = append(parts, s.tr("命中项目: ", "Passive hit: ")+r.PassiveProjectHit)
		}
		excerpt := strings.Join(parts, " · ")
		if excerpt == "" {
			excerpt = s.tr("当前会话自动注入本地记忆与规则上下文", "Local workspace memory and rules assembled for this turn")
		}
		pid := ""
		if len(r.MountedProjects) > 0 {
			pid = r.MountedProjects[0]
		} else if r.PassiveProjectHit != "" {
			pid = r.PassiveProjectHit
		}
		pname := pid
		if pid != "" {
			if p, err := s.mem.GetProject(pid); err == nil && p.Title != "" {
				pname = p.Title
			}
		}
		sub := r.Timestamp.Format("01-02 15:04")
		if r.SessionKind != "" {
			sub += " · " + r.SessionKind
		}
		out = append(out, consoleCiteItem{
			Title:       title,
			Subtitle:    sub,
			Excerpt:     excerpt,
			ProjectID:   pid,
			ProjectName: pname,
			Kind:        "receipt",
		})
	}

	// 2. Mounted project sources (sorted deterministically)
	mounts := normalizedMounts(s.activeSession())
	for _, pid := range mounts {
		pname := pid
		if p, err := s.mem.GetProject(pid); err == nil && p.Title != "" {
			pname = p.Title
		}
		srcs, err := s.mem.LoadProjectSources(pid)
		if err != nil || len(srcs) == 0 {
			continue
		}
		keys := make([]string, 0, len(srcs))
		for k := range srcs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = append(out, consoleCiteItem{
				Title:       k,
				Subtitle:    s.tr("项目源文件", "Project Source") + " · " + pname,
				Excerpt:     consoleExcerpt(srcs[k], 110),
				ProjectID:   pid,
				ProjectName: pname,
				Kind:        "source",
			})
		}
	}
	return out
}

func (s *Shell) consoleRightDrawer() {
	accent := s.consoleAccent()
	tab := s.console.rightDrawerTab
	if tab == "" {
		tab = "cites"
	}

	ui.Column().Key("c-rdrawer").Style(
		style.Width(consoleRightW), style.Height(style.Fill),
		style.Background(theme.Paper), style.NoShrink(true),
	).Children(func() {
		// Drawer Header with 3 tabs + close
		ui.Row().Key("c-rd-hd").Style(
			style.Padding(10, 12), style.Gap(6), style.Align(style.Center), style.NoShrink(true),
		).Children(func() {
			ui.Row().Style(
				style.Grow(1), style.MinWidth(0), style.Padding(3), style.Radius(11), style.Gap(2),
				style.Background(theme.Paper2), style.Align(style.Center),
			).Children(func() {
				tabBtn := func(id, lbl string) {
					active := tab == id
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(600)
					if active {
						bg, fg, fw = theme.Elevated, accent.Primary, style.Weight(700)
						if theme.Skin() == theme.SkinDark {
							bg = theme.Paper3
						}
					}
					ui.Box().Key("c-rd-tab-"+id).Style(
						style.Grow(1), style.Padding(5, 8), style.Radius(8),
						style.Background(bg), style.Hover(style.Background(func() style.Color {
							if active {
								return bg
							}
							return theme.Paper3
						}())),
						style.Align(style.Center), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(lbl).Children(func() {
						ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						s.console.rightDrawerTab = id
						s.invalidate()
					})
				}
				tabBtn("cites", s.tr("引用依据", "Citations"))
				tabBtn("files", s.tr("交付成果", "Artifacts"))
				tabBtn("team", s.tr("团队动态", "Team"))
			})

			iconBtn("c-rd-close", s.tr("关闭右侧边栏", "Close Right Drawer"), iconClose, iconStyle{
				size: 26, fg: theme.Ink3, hover: theme.Paper2, iconPx: 14,
			}).OnClick(func() {
				s.console.rightDrawerOpen = false
				s.invalidate()
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		// Scrollable Drawer Body
		ui.ScrollView().Key("c-rd-scroll").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Padding(14, 14, 24, 14), style.Gap(10)).Children(func() {
				switch tab {
				case "files":
					s.consoleRightDrawerFiles()
				case "team":
					s.consoleRightDrawerTeam()
				default:
					s.consoleRightDrawerCites()
				}
			})
		})
	})
}

func (s *Shell) consoleRightDrawerCites() {
	accent := s.consoleAccent()
	cites := s.consoleCollectCitations()

	ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
		ui.Text(s.tr("实时上下文回执与项目依据", "Live Context Receipts & Sources")).Style(
			style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink2), style.Grow(1),
		)
		ui.Box().Style(style.Padding(1, 7), style.Radius(999), style.Background(theme.Paper2)).Children(func() {
			ui.Text(fmt.Sprint(len(cites))).Style(style.FontSize(11), style.FontWeight(700), style.TextColor(theme.Ink2))
		})
	})

	if len(cites) == 0 {
		ui.Column().Key("c-rd-cites-empty").Style(
			style.Padding(20, 14), style.Radius(14), style.Gap(6),
			style.Background(theme.Paper2), style.Align(style.Center),
		).Children(func() {
			ui.Icon(lucide.BookOpen()).Style(style.FontSize(18), style.TextColor(theme.Ink3))
			ui.Text(s.tr("暂无上下文引用依据", "No citations recorded yet")).Style(style.FontSize(13), style.FontWeight(650), style.TextColor(theme.Ink))
			ui.Text(s.tr("关联项目空间或完成对话轮次后，此处会实时列出引用的源文件与规则回执。", "Mounted project sources and CTX-05 context receipts appear here.")).Style(
				style.FontSize(12), style.TextColor(theme.Ink3), style.LineHeight(1.5),
			)
		})
		return
	}

	for i, item := range cites {
		i, item := i, item
		focused := s.console.focusedCiteIdx == i
		bg, bcol := theme.Elevated, theme.Line
		if focused {
			bg, bcol = accent.Container, accent.Primary
		}
		ui.Column().Key(fmt.Sprintf("c-rd-cite-%d", i)).Style(
			style.Padding(11, 12), style.Radius(12), style.Gap(6),
			style.Background(bg), style.BorderWidth(1), style.BorderColor(bcol),
			style.Cursor(style.CursorPointer),
		).Children(func() {
			ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Padding(1, 6), style.Radius(6), style.Background(accent.Primary), style.NoShrink(true)).Children(func() {
					ui.Text(fmt.Sprintf("[%d]", i+1)).Style(style.FontSize(10.5), style.FontWeight(700), style.TextColor(accent.OnPrimary))
				})
				ui.Text(item.Title).Style(style.FontSize(12.5), style.FontWeight(700), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			})
			if item.Subtitle != "" {
				ui.Text(item.Subtitle).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
			}
			if item.Excerpt != "" {
				ui.Text(item.Excerpt).Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink2))
			}
			if item.ProjectID != "" {
				ui.Row().Style(style.Justify(style.End)).Children(func() {
					ui.Box().Key(fmt.Sprintf("c-rd-cite-jump-%d", i)).Style(
						style.Padding(3, 9), style.Radius(8), style.Background(theme.Paper2),
						style.Hover(style.Background(theme.Paper3)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("查看项目", "Open Project")).Children(func() {
						ui.Text(fmt.Sprintf(s.tr("查看项目 %s →", "Open %s →"), item.ProjectName)).Style(
							style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary), style.SingleLine(true),
						)
					}).OnClick(func() {
						s.console.activeProjectID = item.ProjectID
						s.consoleSwitchView(cViewProjectDetail)
					})
				})
			}
		}).OnClick(func() {
			s.console.focusedCiteIdx = i
			s.invalidate()
		})
	}
}

func (s *Shell) consoleRightDrawerFiles() {
	accent := s.consoleAccent()
	var cards []apps.CardArtifact
	var files []apps.FileArtifact
	if s.data != nil && s.data.Artifacts != nil {
		cards = s.data.Artifacts.ListCards("", "")
		if s.mem != nil {
			files = s.data.Artifacts.ListFiles(s.mem.Root(), "", "")
		}
	}

	ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
		ui.Text(fmt.Sprintf(s.tr("交付成果 (%d)", "Deliverables (%d)"), len(cards)+len(files))).Style(
			style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink2), style.Grow(1),
		)
		ui.Box().Key("c-rd-res-jump").Style(
			style.Padding(3, 9), style.Radius(8), style.Background(theme.Paper2),
			style.Hover(style.Background(accent.Container)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(s.tr("前往资源库", "Open Artifacts")).Children(func() {
			ui.Text(s.tr("前往资源库 →", "Artifacts →")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary))
		}).OnClick(func() {
			s.consoleSwitchView(cViewResources)
		})
	})

	if len(cards) == 0 && len(files) == 0 {
		ui.Column().Key("c-rd-files-empty").Style(
			style.Padding(20, 14), style.Radius(14), style.Gap(6),
			style.Background(theme.Paper2), style.Align(style.Center),
		).Children(func() {
			ui.Icon(lucide.Layers()).Style(style.FontSize(18), style.TextColor(theme.Ink3))
			ui.Text(s.tr("暂无正式交付成果", "No deliverables yet")).Style(style.FontSize(13), style.FontWeight(650), style.TextColor(theme.Ink))
			ui.Text(s.tr("Agent 生成的正式文档、表格和交互卡片将沉淀至资源库，与文件空间严格分离。", "Agent deliverables live in Artifacts, strictly separate from File Space.")).Style(
				style.FontSize(12), style.TextColor(theme.Ink3), style.LineHeight(1.5),
			)
		})
		return
	}

	for _, fa := range files {
		fa := fa
		ui.Row().Key("c-rd-fa-"+fa.ID).Style(
			style.Padding(10, 12), style.Radius(12), style.Gap(9), style.Align(style.Center),
			style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(fa.Name).Children(func() {
			ui.Box().Style(style.Width(28), style.Height(28), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
				ui.Icon(lucide.FileText()).Style(style.FontSize(13), style.TextColor(accent.Primary), style.Margin(style.AutoMargin))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(fa.Name).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(theme.Ink), style.SingleLine(true))
				meta := fmt.Sprintf("%d B · %s", fa.Size, fa.ModTime.Format("01-02 15:04"))
				if fa.ProjectID != "" {
					meta = fa.ProjectID + " · " + meta
				}
				ui.Text(meta).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
			})
		}).OnClick(func() {
			s.consoleSwitchView(cViewResources)
		})
	}

	for _, ca := range cards {
		ca := ca
		ui.Row().Key("c-rd-ca-"+ca.ID).Style(
			style.Padding(10, 12), style.Radius(12), style.Gap(9), style.Align(style.Center),
			style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(ca.Title).Children(func() {
			ui.Box().Style(style.Width(28), style.Height(28), style.Radius(8), style.Background(theme.Paper2), style.NoShrink(true)).Children(func() {
				ui.Icon(lucide.Layers()).Style(style.FontSize(13), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(ca.Title).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(theme.Ink), style.SingleLine(true))
				meta := s.tr("交互卡片", "Card Artifact") + " · " + ca.UpdatedAt.Format("01-02 15:04")
				ui.Text(meta).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
			})
		}).OnClick(func() {
			s.consoleSwitchView(cViewResources)
		})
	}
}

func (s *Shell) consoleRightDrawerTeam() {
	accent := s.consoleAccent()

	// LAN A2A Node status + Peers
	var st a2a.StatusSnapshot
	var peers []a2a.Peer
	var a2aMsgs []a2a.Message
	if s.a2aNode != nil {
		st = s.a2aNode.Status()
		peers = s.a2aNode.Peers()
		a2aMsgs = s.a2aNode.Messages("", 5)
	}

	ui.Column().Key("c-rd-a2a-box").Style(
		style.Padding(11, 12), style.Radius(12), style.Gap(8),
		style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
			dotCol := theme.Ink3
			lbl := s.tr("LAN A2A 未启动", "LAN A2A Offline")
			if st.Running {
				dotCol = theme.Seed(theme.SeedMoss).Primary
				lbl = s.tr("LAN A2A 在线", "LAN A2A Online")
			}
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(dotCol), style.NoShrink(true))
			ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(700), style.TextColor(theme.Ink), style.Grow(1))
			ui.Text(fmt.Sprintf(s.tr("%d 同事", "%d peers"), len(peers))).Style(style.FontSize(11), style.TextColor(theme.Ink3))
		})
		if len(peers) == 0 {
			ui.Text(s.tr("暂未发现局域网在线同事节点，可在设置中开启或手动探测。", "No LAN peers discovered yet. Manage peers in Settings.")).Style(
				style.FontSize(11.5), style.TextColor(theme.Ink3), style.LineHeight(1.45),
			)
		} else {
			for i, p := range peers {
				pCol := theme.Ink3
				if p.Status == "online" {
					pCol = theme.Seed(theme.SeedMoss).Primary
				}
				ui.Row().Key(fmt.Sprintf("c-rd-peer-%d", i)).Style(
					style.Padding(6, 8), style.Radius(9), style.Gap(7), style.Align(style.Center),
					style.Background(theme.Paper2),
				).Children(func() {
					ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(pCol), style.NoShrink(true))
					ui.Text(p.AgentName).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
					ui.Text(p.Addr).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.NoShrink(true))
				})
			}
		}
	})

	if len(a2aMsgs) > 0 {
		ui.Text(s.tr("近期 A2A 消息", "Recent A2A Messages")).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink2))
		for i, am := range a2aMsgs {
			ui.Column().Key(fmt.Sprintf("c-rd-am-%d", i)).Style(
				style.Padding(9, 11), style.Radius(11), style.Gap(3),
				style.Background(theme.Paper2),
			).Children(func() {
				who := am.FromName
				if am.Direction == "out" {
					who = "→ " + am.ToName
				}
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(who).Style(style.FontSize(11.5), style.FontWeight(650), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
					ui.Text(am.SentAt.Format("15:04")).Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
				})
				ui.Text(consoleExcerpt(am.Body, 80)).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
			})
		}
	}

	// Recent Inbox items
	var inboxItems []apps.InboxItem
	if s.data != nil && s.data.Inbox != nil {
		inboxItems = s.data.Inbox.List("all", "all")
	}
	ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Padding(4, 0, 0, 0)).Children(func() {
		ui.Text(fmt.Sprintf(s.tr("收件箱动态 (%d)", "Inbox Activity (%d)"), len(inboxItems))).Style(
			style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink2), style.Grow(1),
		)
		ui.Box().Key("c-rd-ibx-jump").Style(
			style.Padding(3, 9), style.Radius(8), style.Background(theme.Paper2),
			style.Hover(style.Background(accent.Container)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(s.tr("打开待办", "Open Inbox")).Children(func() {
			ui.Text(s.tr("打开待办 →", "Inbox →")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary))
		}).OnClick(func() {
			s.consoleSwitchView(cViewInbox)
		})
	})

	if len(inboxItems) == 0 {
		ui.Text(s.tr("收件箱暂无动态记录", "No inbox items yet")).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Padding(6, 2))
		return
	}
	limit := min(8, len(inboxItems))
	for i := 0; i < limit; i++ {
		it := inboxItems[i]
		ui.Column().Key("c-rd-ibx-"+it.ID).Style(
			style.Padding(10, 12), style.Radius(11), style.Gap(4),
			style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer),
		).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				kindLbl := consoleInboxKindLabel(s, it.Kind)
				ui.Box().Style(style.Padding(1, 7), style.Radius(6), style.Background(accent.Container)).Children(func() {
					ui.Text(kindLbl).Style(style.FontSize(10.5), style.FontWeight(650), style.TextColor(accent.OnContainer))
				})
				stLbl := s.tr("待处理", "Pending")
				if it.Status == apps.InboxDone {
					stLbl = s.tr("已处理", "Done")
				} else if it.Status == apps.InboxSnoozed {
					stLbl = s.tr("稍后", "Snoozed")
				}
				ui.Text(stLbl).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.Grow(1))
				ui.Text(it.UpdatedAt.Format("15:04")).Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
			})
			ui.Text(it.Title).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(theme.Ink), style.SingleLine(true))
			if it.Resolution != "" {
				ui.Text("✓ "+it.Resolution).Style(style.FontSize(11), style.TextColor(accent.Primary), style.SingleLine(true))
			} else if it.Body != "" {
				ui.Text(consoleExcerpt(it.Body, 76)).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.SingleLine(true))
			}
		}).OnClick(func() {
			s.consoleSwitchView(cViewInbox)
		})
	}
}

func consoleInboxKindLabel(s *Shell, kind string) string {
	switch kind {
	case apps.InboxA2A:
		return s.tr("跨人协作", "A2A")
	case apps.InboxApproval:
		return s.tr("动作审批", "Approval")
	case apps.InboxDeadline:
		return s.tr("截止提醒", "Deadline")
	default:
		return s.tr("待归档", "Triage")
	}
}

// ==================== X-RAY ARCHITECTURE BANNER ====================

func (s *Shell) consoleXrayBanner() {
	accent := s.consoleAccent()
	slots := []struct {
		name string
		jump func()
	}{
		{"project.businessPanel", func() {
			if s.mem != nil {
				if ps := s.mem.ListProjects(false); len(ps) > 0 {
					s.console.activeProjectID = ps[0].ID
					s.consoleSwitchView(cViewProjectDetail)
					return
				}
			}
			s.consoleSwitchView(cViewProjects)
		}},
		{"files.businessFolders", func() { s.consoleSwitchView(cViewFiles) }},
		{"workbench.artifactViewer", func() {
			if wbs := s.workbenchSessions(); len(wbs) > 0 {
				s.switchSession(wbs[0].ID)
				s.consoleSwitchView(cViewChat)
				return
			}
			s.openNewWorkbenchModal()
		}},
		{"chat.actionCard", func() {
			s.switchSession(mainSessionID)
			s.consoleSwitchView(cViewChat)
		}},
		{"domain.registry", func() { s.consoleSwitchView(cViewSettings) }},
	}

	ui.Column().Key("c-xray-banner").Style(style.Width(style.Fill), style.NoShrink(true)).Children(func() {
		ui.Row().Style(
			style.Width(style.Fill), style.Padding(7, 16), style.Gap(8), style.Align(style.Center),
			style.Background(theme.Paper2), style.Wrap(true),
		).Children(func() {
			ui.Row().Style(style.Gap(5), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				ui.Icon(lucide.ScanEye()).Style(style.FontSize(13), style.TextColor(accent.Primary))
				ui.Text(s.tr("架构透视", "Architecture X-Ray")).Style(style.FontSize(12), style.FontWeight(750), style.TextColor(accent.Primary))
			})
			ui.Row().Style(style.Gap(6), style.Wrap(true), style.Grow(1), style.MinWidth(0)).Children(func() {
				for _, sl := range slots {
					sl := sl
					ui.Box().Key("c-xray-slot-"+sl.name).Style(
						style.Padding(2, 9), style.Radius(8),
						style.Background(theme.Elevated), style.BorderWidth(1), style.BorderStyle(style.Dashed), style.BorderColor(accent.Primary),
						style.Hover(style.Background(accent.Container)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(sl.name).Children(func() {
						ui.Text(sl.name).Style(style.FontSize(11), style.FontWeight(650), style.TextColor(accent.Primary), style.SingleLine(true))
					}).OnClick(sl.jump)
				}
			})
			iconBtn("c-xray-close", s.tr("退出架构透视", "Close X-Ray"), iconClose, iconStyle{
				size: 22, fg: theme.Ink3, hover: theme.Paper3, iconPx: 12,
			}).OnClick(func() {
				s.console.xrayMode = false
				s.invalidate()
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
	})
}

// ==================== TOPBAR FEED MODAL (「动态」) ====================

func (s *Shell) consoleFeedModal() {
	accent := s.consoleAccent()
	var projects []memory.ProjectMeta
	var receipts []memory.ContextReceipt
	if s.mem != nil {
		projects = s.mem.ListProjects(false)
		receipts = s.mem.RecentContextReceipts(5)
	}
	var pendingInbox []apps.InboxItem
	if s.data != nil && s.data.Inbox != nil {
		pendingInbox = s.data.Inbox.List("all", apps.InboxPending)
	}
	var a2aSt a2a.StatusSnapshot
	var peers []a2a.Peer
	if s.a2aNode != nil {
		a2aSt = s.a2aNode.Status()
		peers = s.a2aNode.Peers()
	}

	closeFeed := func() {
		s.console.feedOpen = false
		s.invalidate()
	}

	ui.Box().Key("c-feed-scrim").Style(
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
		style.Background(style.RGBA(0, 0, 0, 0.24)), style.ZIndex(50),
		style.Align(style.Center), style.Justify(style.Center),
	).Children(func() {
		ui.Column().Key("c-feed-card").Style(
			style.Width(620), style.MaxHeight(580), style.Radius(16),
			style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 42, Spread: -10, Color: style.RGBA(0, 0, 0, 0.24)}),
		).Children(func() {
			// Header
			ui.Row().Style(style.Padding(16, 20), style.Align(style.Center), style.Gap(10), style.NoShrink(true)).Children(func() {
				ui.Box().Style(style.Width(28), style.Height(28), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
					ui.Icon(lucide.Activity()).Style(style.FontSize(14), style.TextColor(accent.Primary), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(s.tr("工作区与团队动态", "Workspace & Team Feed")).Style(style.FontSize(15.5), style.FontWeight(750), style.TextColor(theme.Ink))
					ui.Text(s.tr("实时汇总活跃项目、待处理收件箱/A2A、上下文回执与在线节点", "Live summary of active projects, inbox/A2A, context receipts & peers")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
				})
				iconBtn("c-feed-close", s.tr("关闭动态面板", "Close Feed"), iconClose, iconStyle{
					size: 28, fg: theme.Ink3, hover: theme.Paper2, iconPx: 14,
				}).OnClick(closeFeed)
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

			ui.ScrollView().Key("c-feed-scroll").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				ui.Column().Style(style.Padding(16, 20, 20, 20), style.Gap(16)).Children(func() {
					sectionHdr := func(title string, count int, linkKey, linkLbl string, onLink func()) {
						ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
							ui.Text(title).Style(style.FontSize(12.5), style.FontWeight(700), style.TextColor(theme.Ink))
							ui.Box().Style(style.Padding(1, 7), style.Radius(999), style.Background(theme.Paper2)).Children(func() {
								ui.Text(fmt.Sprint(count)).Style(style.FontSize(10.5), style.FontWeight(700), style.TextColor(theme.Ink2))
							})
							ui.Box().Style(style.Grow(1))
							if linkLbl != "" {
								ui.Box().Key(linkKey).Style(
									style.Padding(2, 8), style.Radius(7), style.Hover(style.Background(theme.Paper2)),
									style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(linkLbl).Children(func() {
									ui.Text(linkLbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary))
								}).OnClick(onLink)
							}
						})
					}

					// 1. Active Projects
					sectionHdr(s.tr("活跃项目", "Active Projects"), len(projects), "c-feed-all-proj", s.tr("全部项目 →", "All Projects →"), func() {
						s.consoleSwitchView(cViewProjects)
					})
					if len(projects) == 0 {
						ui.Text(s.tr("暂无活跃项目", "No active projects")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
					} else {
						limit := min(4, len(projects))
						ui.Column().Style(style.Gap(6)).Children(func() {
							for i := 0; i < limit; i++ {
								p := projects[i]
								ui.Row().Key("c-feed-p-"+p.ID).Style(
									style.Padding(9, 12), style.Radius(10), style.Gap(8), style.Align(style.Center),
									style.Background(theme.Paper2), style.Hover(style.Background(accent.Container)),
									style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(p.Title).Children(func() {
									ui.Text(p.Title).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
									ui.Text(fmt.Sprintf(s.tr("%d 源文件", "%d sources"), p.SourceCount)).Style(style.FontSize(11), style.TextColor(theme.Ink3))
								}).OnClick(func() {
									s.console.activeProjectID = p.ID
									s.consoleSwitchView(cViewProjectDetail)
								})
							}
						})
					}

					// 2. Pending Inbox & A2A
					sectionHdr(s.tr("待处理收件箱与 A2A", "Pending Inbox & A2A"), len(pendingInbox), "c-feed-all-ibx", s.tr("前往待办 →", "Open Inbox →"), func() {
						s.consoleSwitchView(cViewInbox)
					})
					if len(pendingInbox) == 0 {
						ui.Text(s.tr("收件箱已清空，无待审批或 A2A 请求", "Inbox is clear")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
					} else {
						limit := min(4, len(pendingInbox))
						ui.Column().Style(style.Gap(6)).Children(func() {
							for i := 0; i < limit; i++ {
								it := pendingInbox[i]
								ui.Row().Key("c-feed-ibx-"+it.ID).Style(
									style.Padding(9, 12), style.Radius(10), style.Gap(8), style.Align(style.Center),
									style.Background(theme.Paper2), style.Hover(style.Background(accent.Container)),
									style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(it.Title).Children(func() {
									ui.Box().Style(style.Padding(1, 7), style.Radius(6), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
										ui.Text(consoleInboxKindLabel(s, it.Kind)).Style(style.FontSize(10.5), style.FontWeight(650), style.TextColor(accent.OnContainer))
									})
									ui.Text(it.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
								}).OnClick(func() {
									s.consoleSwitchView(cViewInbox)
								})
							}
						})
					}

					// 3. Recent Context Receipts
					sectionHdr(s.tr("近期上下文回执", "Recent Context Receipts"), len(receipts), "c-feed-all-cites", s.tr("在侧栏查看 →", "Inspect in Drawer →"), func() {
						s.console.feedOpen = false
						s.switchSession(mainSessionID)
						s.console.view = cViewChat
						s.console.rightDrawerOpen = true
						s.console.rightDrawerTab = "cites"
						s.invalidate()
					})
					if len(receipts) == 0 {
						ui.Text(s.tr("尚无上下文装配回执记录", "No context receipts yet")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
					} else {
						limit := min(3, len(receipts))
						ui.Column().Style(style.Gap(6)).Children(func() {
							for i := 0; i < limit; i++ {
								r := receipts[i]
								lbl := strings.TrimSpace(r.PromptPreview)
								if lbl == "" {
									lbl = s.tr("上下文回执", "Context Receipt")
								}
								ui.Row().Key(fmt.Sprintf("c-feed-rcp-%d", i)).Style(
									style.Padding(8, 12), style.Radius(10), style.Gap(8), style.Align(style.Center),
									style.Background(theme.Paper2),
								).Children(func() {
									ui.Text(lbl).Style(style.FontSize(12), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
									ui.Text(r.Timestamp.Format("15:04")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
								})
							}
						})
					}

					// 4. Online A2A Peers
					sectionHdr(s.tr("在线 A2A 同事节点", "Online A2A Peers"), a2aSt.OnlinePeers, "c-feed-a2a-cfg", s.tr("团队设置 →", "Team Settings →"), func() {
						s.consoleSwitchView(cViewSettings)
					})
					if len(peers) == 0 {
						stTxt := s.tr("LAN A2A 当前未开启", "LAN A2A is currently stopped")
						if a2aSt.Running {
							stTxt = s.tr("LAN A2A 在线 · 暂未发现局域网同事节点", "LAN A2A running · no peers discovered yet")
						}
						ui.Text(stTxt).Style(style.FontSize(12), style.TextColor(theme.Ink3))
					} else {
						ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
							for i, p := range peers {
								pCol := theme.Ink3
								if p.Status == "online" {
									pCol = theme.Seed(theme.SeedMoss).Primary
								}
								ui.Row().Key(fmt.Sprintf("c-feed-peer-%d", i)).Style(
									style.Padding(5, 10), style.Radius(999), style.Gap(6), style.Align(style.Center),
									style.Background(theme.Paper2),
								).Children(func() {
									ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(pCol))
									ui.Text(p.AgentName).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
									ui.Text(p.Addr).Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
								})
							}
						})
					}
				})
			})
		})
	})
}

// ==================== NEW WORKBENCH MODAL (NO LOCAL PATH PICKER) ====================

func (s *Shell) consoleNewWorkbenchModal() {
	accent := s.consoleAccent()
	nameSig := s.strSig("console:newwb-name", &s.console.newWBName)
	purposeSig := s.strSig("console:newwb-purpose", &s.console.newWBPurpose)

	closeModal := func() {
		s.console.newWBOpen = false
		s.invalidate()
	}

	submit := func() {
		name := strings.TrimSpace(nameSig.Peek())
		if name == "" {
			name = strings.TrimSpace(s.console.newWBName)
		}
		purpose := strings.TrimSpace(purposeSig.Peek())
		if purpose == "" {
			purpose = strings.TrimSpace(s.console.newWBPurpose)
		}
		rec := s.StartWorkbenchSession(name)
		if purpose != "" {
			for i := range s.sess.records {
				if s.sess.records[i].ID == rec.ID {
					s.sess.records[i].Preview = purpose
					break
				}
			}
			s.saveSessions()
			s.setStr("console:input", &s.console.inputDraft, purpose)
		}
		s.setStr("console:newwb-name", &s.console.newWBName, "")
		s.setStr("console:newwb-purpose", &s.console.newWBPurpose, "")
		s.consoleToast(fmt.Sprintf(s.tr("已创建工作台「%s」", "Created workbench %q"), rec.Title))
	}

	ui.Box().Key("c-newwb-scrim").Style(
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
		style.Background(style.RGBA(0, 0, 0, 0.24)), style.ZIndex(52),
		style.Align(style.Center), style.Justify(style.Center),
	).Children(func() {
		ui.Column().Key("c-newwb-card").Style(
			style.Width(460), style.Padding(20, 22), style.Radius(16), style.Gap(14),
			style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 40, Spread: -10, Color: style.RGBA(0, 0, 0, 0.24)}),
		).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Box().Style(style.Width(28), style.Height(28), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
					ui.Icon(lucide.Folder()).Style(style.FontSize(14), style.TextColor(accent.Primary), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(s.tr("新建工作台会话", "New Workbench Session")).Style(style.FontSize(15), style.FontWeight(750), style.TextColor(theme.Ink))
					ui.Text(s.tr("专注深度执行、Diff 审阅与终端轨迹", "Focused execution thread with Diff review and terminal trace")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
				})
				iconBtn("c-newwb-close", s.tr("关闭弹窗", "Close modal"), iconClose, iconStyle{
					size: 26, fg: theme.Ink3, hover: theme.Paper2, iconPx: 14,
				}).OnClick(closeModal)
			})

			ui.Column().Style(style.Gap(5)).Children(func() {
				ui.Text(s.tr("工作台名称", "Session Name")).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink2))
				s.bindInput("console:newwb-name", &s.console.newWBName, nil).
					Placeholder(s.tr("例如：计费接口架构评审（留空自动编号）", "e.g., Billing API Review (auto-numbered if blank)")).
					OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyEnter && k.Mods == 0 {
							s.console.newWBName = k.Text()
							submit()
							return true
						}
						return false
					}).Key("c-newwb-name").Style(
					style.Width(style.Fill), style.Height(36), style.Padding(0, 12), style.Radius(10),
					style.FontSize(13), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
				)
			})

			ui.Column().Style(style.Gap(5)).Children(func() {
				ui.Text(s.tr("任务目标（可选）", "Purpose (Optional)")).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink2))
				s.bindInput("console:newwb-purpose", &s.console.newWBPurpose, nil).
					Placeholder(s.tr("简要描述本工作台要推进的评审或实现目标…", "Brief goal or review scope for this workbench…")).
					Key("c-newwb-purpose").Style(
					style.Width(style.Fill), style.Height(36), style.Padding(0, 12), style.Radius(10),
					style.FontSize(13), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
				)
			})

			// Explicit auto-allocated workspace notice (NO local path picker!)
			ui.Row().Key("c-newwb-notice").Style(
				style.Padding(9, 12), style.Radius(10), style.Gap(8), style.Align(style.Center),
				style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(accent.Primary), style.NoShrink(true))
				ui.Text(s.tr("系统将自动分配隔离工作区，无需手动选择本地目录路径。", "Workspace is auto-allocated by Agent Lite — no local path picker needed.")).Style(
					style.FontSize(11.5), style.TextColor(theme.Ink2), style.LineHeight(1.45), style.Grow(1),
				)
			})

			ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
				ui.Box().Key("c-newwb-cancel").Style(
					style.Padding(7, 14), style.Radius(10), style.Background(theme.Paper2),
					style.Hover(style.Background(theme.Paper3)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("取消", "Cancel")).Children(func() {
					ui.Text(s.tr("取消", "Cancel")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2))
				}).OnClick(closeModal)

				s.consolePrimaryBtn("c-newwb-create", s.tr("创建并进入", "Create & Open"), submit)
			})
		})
	})
}

// ==================== CONSOLE TRANSIENT TOAST OVERLAY ====================

func (s *Shell) consoleToastOverlay() {
	if strings.TrimSpace(s.console.toastMsg) == "" {
		return
	}
	if !s.console.toastUntil.IsZero() && s.panel != nil && time.Now().After(s.console.toastUntil) {
		return
	}
	accent := s.consoleAccent()
	ui.Column().Key("c-toast-wrap").Style(
		style.Position(style.Absolute), style.Bottom(20), style.Left(0), style.Right(0),
		style.Align(style.Center), style.ZIndex(70),
	).PassThrough(true).Children(func() {
		ui.Row().Key("c-toast-pill").Style(
			style.Padding(8, 14), style.Radius(999), style.Gap(7), style.Align(style.Center),
			style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(style.BoxShadow{X: 0, Y: 10, Blur: 26, Spread: -6, Color: style.RGBA(0, 0, 0, 0.22)}),
			style.Cursor(style.CursorPointer),
		).Children(func() {
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(accent.Primary), style.NoShrink(true))
			ui.Text(s.console.toastMsg).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
		}).OnClick(func() {
			s.console.toastMsg = ""
			s.invalidate()
		})
	})
}
