package shell

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/theme"
)

// ==================== UNIFIED SINGLE-FRAME PROJECT WORKSPACE ====================
//
// "One Project, One Fixed Frame" (一个项目、一个固定画框):
//   - Fixed 48px Header: ← 项目 / Title + 1 unified origin pill + actionable attention
//     pill + 共享 + ⋯ menu (项目设置, 打开代码工作台 ↗, 在小窗中打开 ↗, 添加/隐藏看板, 归档项目).
//   - Left Pane : 项目助手 (private per-user orchestrator chat) + 后台单独做 chip.
//   - Right Pane: 任务 (tasks + proposals + scheduled) | 文件 (truthful outputs + sources)
//                 | [讨论] (only when shared / >1 member / saved messages)
//                 | [案卷 / 看板] (vertical module first tab, or optional legacy board).
//   - Responsive 1-column frame when torn out into a compact HostFloatingCard.

type claudeProjUIState struct {
	rightTab     string            // "tasks" | "files" | "room" | "module" | "board"
	visitedTabs  map[string]string // projectID -> last picked rightTab
	cardTabs     map[string]string // projectID -> last picked 1-col tab on floating card
	openThreadID string            // non-empty -> right pane drills into this task
	openFileKey  string            // non-empty -> right pane previews this file
	fileRawMode  bool
	moreMenuOpen bool
	deleteArmed  bool

	showResolved    bool
	threadSearch    string
	newThreadOpen   bool
	newThreadTitle  string
	newThreadPrompt string
	newThreadTarget string // "auto" | "cloud" | "local"
	newThreadDir    string

	coordDrafts    map[string]string
	coordBtwMode   map[string]bool // project -> next message spins off a background task
	coordModelOpen bool
	subDrafts      map[string]string
	localDirOpen   bool
	localDirDraft  string

	// Persistent focus & scroll states (NEVER recreated on s.invalidate()!)
	coordFocusSig *ui.Signal[bool]
	subFocusSig   *ui.Signal[bool]
	coordInput    cockpitInput
	subInput      cockpitInput
	coordScroll   *ui.ScrollState
	subScroll     *ui.ScrollState
	lastCoordProj string
	lastSubSess   string

	// Context / Memory drafts
	ctxLoadedProj string
	ctxInstrDraft string
	ctxMemDraft   string
	ctxMemQuick   string
	ctxMemEditing bool

	// Scheduled task modal drafts
	schedNewOpen bool
	schedTitle   string
	schedSpec    string
	schedPrompt  string

	// Project Settings modal
	settingsOpen    bool
	settingsTab     string // "general" | "memory" | "notifications" | "environment"
	settingsLoaded  string
	setGoalDraft    string
	setInstrDraft   string
	setEnvNameDraft string
	setRepoURL      string
	setRepoBranch   string
	setRepoLocal    string
	setTrustedDir   string
	setDomainsDraft string
	setSetupScript  string
	setDotEnvDraft  string
	setFeedback     string
	setFeedbackErr  bool
}

var (
	cpUIMu  sync.Mutex
	cpUIMap = map[*Shell]*claudeProjUIState{}
)

func cpUI(s *Shell) *claudeProjUIState {
	cpUIMu.Lock()
	defer cpUIMu.Unlock()
	if st, ok := cpUIMap[s]; ok {
		return st
	}
	st := &claudeProjUIState{
		rightTab:        "tasks",
		visitedTabs:     map[string]string{},
		cardTabs:        map[string]string{},
		newThreadTarget: ProjTargetAuto,
		settingsTab:     "general",
		coordDrafts:     map[string]string{},
		coordBtwMode:    map[string]bool{},
		subDrafts:       map[string]string{},
		coordFocusSig:   ui.NewSignal(false),
		subFocusSig:     ui.NewSignal(false),
		coordScroll:     ui.NewScrollState(),
		subScroll:       ui.NewScrollState(),
	}
	cpUIMap[s] = st
	return st
}

func (s *Shell) openClaudeProjectSettings(p memory.ProjectMeta) {
	st := cpUI(s)
	cfg := s.GetClaudeProjectConfig(p.ID)
	rules := ""
	if s.mem != nil {
		rules = strings.TrimSpace(s.mem.ReadProjectRules(p.ID))
	}
	st.moreMenuOpen = false
	st.deleteArmed = false
	st.settingsOpen = true
	if st.settingsTab == "" {
		st.settingsTab = "general"
	}
	st.settingsLoaded = p.ID
	st.setFeedback = ""
	st.setFeedbackErr = false
	s.setStr("cp:set:goal", &st.setGoalDraft, cfg.InitialGoal)
	s.setStr("cp:set:instr", &st.setInstrDraft, rules)
	s.setStr("cp:set:envname", &st.setEnvNameDraft, cfg.Environment.Name)
	s.setStr("cp:set:domains", &st.setDomainsDraft, strings.Join(cfg.Environment.AllowedDomains, "\n"))
	s.setStr("cp:set:setup", &st.setSetupScript, cfg.Environment.SetupScript)
	s.setStr("cp:set:dotenv", &st.setDotEnvDraft, s.FormatProjectEnvVarsDotEnv(p.ID))
	s.setStr("cp:ctx:mem", &st.ctxMemDraft, s.ReadProjectAutoMemory(p.ID))
	s.invalidate()
}

// projectModulePanelInfo reports whether an installed vertical module owns a
// custom panel for p.Kind (such as legal-case -> "案卷").
func (s *Shell) projectModulePanelInfo(p memory.ProjectMeta) (bool, string) {
	if s == nil || p.Kind == "" || p.Kind == "general" {
		return false, ""
	}
	labelFor := func(raw string) string {
		if p.Kind == legalCategoryID {
			return s.tr("案卷", "Dossier")
		}
		lbl := strings.TrimSpace(raw)
		if rs := []rune(lbl); len(rs) > 3 && strings.HasSuffix(lbl, "项目") {
			lbl = strings.TrimSuffix(lbl, "项目")
		}
		if lbl == "" {
			lbl = s.tr("专案", "Module")
		}
		return lbl
	}
	if mod, ok := s.moduleRegistry().Lookup(p.Kind); ok && mod.Enabled && mod.RenderProjectPanel != nil {
		return true, labelFor(mod.Name)
	}
	for _, m := range s.moduleRegistry().All() {
		if !m.Enabled || m.RenderProjectPanel == nil {
			continue
		}
		for _, cat := range m.Categories {
			if cat.ID == p.Kind {
				return true, labelFor(cat.Label)
			}
		}
	}
	if mod, _, ok := s.moduleRegistry().ResolveProjectPanel(p.Kind); ok {
		for _, cat := range mod.Categories {
			if cat.ID == p.Kind && strings.TrimSpace(cat.Label) != "" {
				return true, labelFor(cat.Label)
			}
		}
		return true, labelFor(mod.Name)
	}
	return false, ""
}

func (s *Shell) projectHasLegacyBoardData(p memory.ProjectMeta) bool {
	if len(s.projectTodos(p)) > 0 {
		return true
	}
	var biz *bizProjectData
	if s.isTeamProject(p.ID) {
		biz = s.bizTeamData(p.ID)
	} else {
		st := bizExt(s)
		st.mu.Lock()
		s.bizLoadLocked(st)
		biz = st.disk.Projects[bizNormalizeSlug(p.ID)]
		st.mu.Unlock()
	}
	if biz == nil {
		return false
	}
	return len(biz.DevPRs) > 0 || len(biz.Milestones) > 0 || len(biz.Deliverables) > 0 || len(biz.ContentRows) > 0
}

type projectRightTabSpec struct {
	ID    string
	Label string
	Badge int
	Alert bool
}

func (s *Shell) buildProjectRightTabs(
	p memory.ProjectMeta,
	cfg ClaudeProjectConfig,
	rawRequested string,
	waitingCnt, activeThreadTotal, pendingProposals, fileTotal int,
) (tabs []projectRightTabSpec, activeRight string, hasModule bool) {
	st := cpUI(s)
	hasModule, modLabel := s.projectModulePanelInfo(p)
	showRoom := s.projectShouldShowRoomTab(p)
	showBoard := !hasModule && (cfg.BoardEnabled || s.projectHasLegacyBoardData(p) ||
		rawRequested == "business" || rawRequested == "overview" || rawRequested == "board")

	if hasModule {
		tabs = append(tabs, projectRightTabSpec{ID: "module", Label: modLabel})
	}
	taskAlert := waitingCnt+pendingProposals > 0
	taskBadge := activeThreadTotal
	if taskAlert {
		taskBadge = waitingCnt + pendingProposals
	}
	tabs = append(tabs, projectRightTabSpec{
		ID:    "tasks",
		Label: s.tr("任务", "Tasks"),
		Badge: taskBadge,
		Alert: taskAlert,
	})
	tabs = append(tabs, projectRightTabSpec{
		ID:    "files",
		Label: s.tr("文件", "Files"),
		Badge: fileTotal,
	})
	if showRoom {
		tabs = append(tabs, projectRightTabSpec{
			ID:    "room",
			Label: s.tr("讨论", "Discuss"),
			Badge: s.projectRoomBadgeCount(p.ID),
		})
	}
	if showBoard {
		tabs = append(tabs, projectRightTabSpec{
			ID:    "board",
			Label: s.tr("看板", "Board"),
		})
	}
	var hasExplicitLoops bool
	var loopActiveCnt int
	if s.isLoopsEnabled() {
		hasExplicitLoops, loopActiveCnt = s.projectHasExplicitLoops(p.ID)
	}
	showLoops := s.isLoopsEnabled() && (cfg.LoopsEnabled || hasExplicitLoops || rawRequested == "loops")
	if showLoops {
		tabs = append(tabs, projectRightTabSpec{
			ID:    "loops",
			Label: "Loops",
			Badge: loopActiveCnt,
			Alert: loopActiveCnt > 0,
		})
	}

	hasTab := func(id string) bool {
		for _, tb := range tabs {
			if tb.ID == id {
				return true
			}
		}
		return false
	}

	mapped := ""
	switch rawRequested {
	case "files", "context", "views":
		mapped = "files"
	case "room", "collab":
		if showRoom {
			mapped = "room"
		} else {
			mapped = "tasks"
		}
	case "business", "overview", "board":
		if hasModule {
			mapped = "module"
		} else {
			mapped = "board"
		}
	case "module":
		if hasModule {
			mapped = "module"
		}
	case "tasks", "threads", "scheduled":
		mapped = "tasks"
	case "loops":
		if showLoops {
			mapped = "loops"
		}
	}

	switch {
	case mapped != "" && hasTab(mapped):
		activeRight = mapped
	case st.visitedTabs[p.ID] != "" && hasTab(st.visitedTabs[p.ID]):
		activeRight = st.visitedTabs[p.ID]
	case hasModule:
		activeRight = "module"
	default:
		activeRight = "tasks"
	}
	st.rightTab = activeRight
	return tabs, activeRight, hasModule
}

// consoleClaudeProjectCockpit renders the unified "One Project, One Fixed Frame"
// workspace on both the main Board and torn-out floating cards.
func (s *Shell) consoleClaudeProjectCockpit(p memory.ProjectMeta, dm consoleDomainModule, rc moduleRenderCtx) {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	st := cpUI(s)
	cfg := s.GetClaudeProjectConfig(p.ID)
	coordRec := s.EnsureProjectCoordinatorSession(p.ID)
	inCard := s.currentSurfaceHost() == HostFloatingCard
	cardF := s.currentSurfaceFragment()

	if st.lastCoordProj != p.ID {
		st.lastCoordProj = p.ID
		st.openThreadID = ""
		st.openFileKey = ""
		st.moreMenuOpen = false
		st.deleteArmed = false
		st.localDirOpen = false
		st.coordScroll.ScrollTo(0, math.MaxFloat32)
	}

	setTab := s.projectTabSetter(p.ID)
	rawTab := s.cardLocalField("proj:tab:"+p.ID, s.console.projectDetailTab)
	if rawTab == "rules" {
		setTab("")
		st.settingsTab = "general"
		s.openClaudeProjectSettings(p)
		rawTab = ""
	}

	threadsList, _ := s.ListProjectThreads(context.Background(), "", p.ID, true)
	waitingCnt := len(threadsList.Waiting)
	workingCnt := len(threadsList.Working)
	idleCnt := len(threadsList.Idle)
	activeThreadTotal := waitingCnt + workingCnt + idleCnt

	collab, isTeam := s.collabFor(p.ID)
	pendingProposals := 0
	if isTeam {
		pendingProposals = len(collab.props)
	}
	actionNeeded := waitingCnt + pendingProposals

	fileCol := s.collectProjectFiles(p, cfg)
	rightTabs, activeRight, hasModule := s.buildProjectRightTabs(
		p, cfg, rawTab, waitingCnt, activeThreadTotal, pendingProposals, fileCol.TotalCount(),
	)
	sc := ve.projectScope(p)

	leaveArchivedOrDeleted := func() {
		ve.projDeleteConfirmID = ""
		st.moreMenuOpen = false
		st.settingsOpen = false
		st.deleteArmed = false
		if cardF != nil {
			cardF.setField("card:proj_id", "")
			if s.console.activeProjectID == p.ID {
				s.console.activeProjectID = ""
			}
			s.invalidate()
			return
		}
		s.console.activeProjectID = ""
		s.consoleSwitchView(cViewProjects)
	}

	archiveNow := func() {
		if s.mem == nil {
			return
		}
		if err := s.mem.ArchiveProjectSpace(p.ID); err != nil {
			s.viewsSetNotice(s.tr("归档失败：", "Archive failed: ") + s.teamErrText(err))
			return
		}
		s.UnmountProjectFromAllSessions(p.ID)
		leaveArchivedOrDeleted()
		s.viewsSetNotice(s.tr("已归档项目：", "Archived project: ") + p.Title)
	}

	selectRightTab := func(id string) {
		st.rightTab = id
		st.visitedTabs[p.ID] = id
		if id != "tasks" {
			st.openThreadID = ""
		}
		if id != "files" {
			st.openFileKey = ""
		}
		setTab(id)
		s.invalidate()
	}

	s.consoleModalRoot("cp-cockpit", ui.Column().Key("cp-cockpit-"+p.ID).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Background(theme.Surface), style.Position(style.Relative), modalHostStyle(),
	), func() {
		// 1. Fixed 48px Top Header Bar — never teleports or disappears!
		ui.Row().Key("cp-top-bar").Style(
			style.Height(48), style.Width(style.Fill), style.Padding(0, 16),
			style.Align(style.Center), style.Gap(10), style.NoShrink(true),
			style.Background(theme.Surface),
		).Children(func() {
			if !inCard {
				s.consoleQuietBtn("cp-back", s.tr("← 项目", "← Projects"), func() {
					st.settingsOpen = false
					st.moreMenuOpen = false
					st.openThreadID = ""
					st.openFileKey = ""
					s.consoleSwitchView(cViewProjects)
				})
			}
			ui.Text(p.Title).Style(
				style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink),
				style.SingleLine(true), style.MinWidth(0),
			)

			// Single unified origin badge (no duplicate cloud icons!)
			s.renderProjectOriginBadge(p, sc)

			if actionNeeded > 0 {
				waitLbl := fmt.Sprintf(s.tr("● %d 项等你决定", "● %d needs you"), actionNeeded)
				ui.Box().Key("cp-top-needs-you").Style(
					style.Height(24), style.Padding(0, 10), style.Radius(999),
					style.Background(theme.WaitBg), style.Align(style.Center), style.Justify(style.Center),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(waitLbl).Children(func() {
					ui.Text(waitLbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.WaitFg), style.SingleLine(true))
				}).OnClick(func() {
					st.cardTabs[p.ID] = "tasks"
					selectRightTab("tasks")
					if waitingCnt == 1 && pendingProposals == 0 {
						st.openThreadID = threadsList.Waiting[0].SessionID
						s.invalidate()
					}
				})
			}
			if workingCnt > 0 {
				s.consolePill(fmt.Sprintf(s.tr("◌ %d 进行中", "◌ %d running"), workingCnt), theme.RunBg, theme.RunFg)
			}

			ui.Spacer()

			s.renderProjectLANShareButton(p, sc)

			iconBtn("cp-more-btn", s.tr("更多操作", "More actions"), lucide.Ellipsis(), iconStyle{
				size: 30, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 16,
				on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: st.moreMenuOpen,
			}).OnClick(func() {
				open := st.moreMenuOpen
				s.closeConsolePopovers()
				st.moreMenuOpen = !open
				s.invalidate()
			})
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		// Immediate Cloud Server Offline Alert Banner (for primary cloud server projects)
		if s.isPrimaryServerTeamProject(p.ID) {
			s.ensureCloudReachabilityProbe()
			if !s.isCloudReachable() {
				ui.Box().Key("cp-offline-wrap").Style(
					style.Width(style.Fill), style.Padding(8, 16), style.NoShrink(true),
					style.Background(theme.Surface),
				).Children(func() {
					s.renderCloudUnreachableBanner("cp-offline-" + p.ID)
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
			}
		}

		if note := strings.TrimSpace(ve.notice); note != "" && (ve.noticeView == "" || ve.noticeView == s.console.view) {
			ui.Row().Key("cp-notice").Style(
				style.Padding(7, 16), style.Background(accent.Container), style.Align(style.Center), style.Gap(8), style.NoShrink(true),
			).Children(func() {
				ui.Text(note).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(accent.OnContainer), style.Grow(1))
			})
		}

		// 2. Workspace Body:
		//    - Full Board: Dual-Pane Split (Left 项目助手 | Right 任务/文件/[讨论]/[案卷|看板])
		//    - Torn-Out Floating Card (inCard): Responsive 1-Column Frame with 对话 + Right Tabs
		if inCard {
			cardActive := st.cardTabs[p.ID]
			if rawTab != "" && rawTab != "cockpit" {
				cardActive = activeRight
			}
			if cardActive == "" {
				if hasModule {
					cardActive = "module"
				} else {
					cardActive = "chat"
				}
			}
			if cardActive != "chat" {
				valid := false
				for _, tb := range rightTabs {
					if tb.ID == cardActive {
						valid = true
						break
					}
				}
				if !valid {
					cardActive = "chat"
				}
			}

			ui.Row().Key("cp-card-tabs").Style(
				style.Height(38), style.Padding(0, 12), style.Align(style.Center), style.Gap(4),
				style.Background(theme.Surface), style.NoShrink(true), style.Wrap(true),
			).Children(func() {
				allCardTabs := append([]projectRightTabSpec{{ID: "chat", Label: s.tr("对话", "Chat")}}, rightTabs...)
				for _, tb := range allCardTabs {
					tb := tb
					isOn := cardActive == tb.ID
					s.renderProjectTabPill("cp-ctab-"+tb.ID, tb.Label, tb.Badge, tb.Alert, isOn, func() {
						st.cardTabs[p.ID] = tb.ID
						if tb.ID == "chat" {
							setTab("cockpit")
							s.invalidate()
							return
						}
						selectRightTab(tb.ID)
					})
				}
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

			if cardActive == "chat" {
				s.renderClaudeProjectMainChatPane(p, cfg, coordRec, threadsList, true)
			} else {
				st.rightTab = cardActive
				s.renderClaudeProjectRightBody(p, dm, rc, cfg, threadsList, collab, isTeam)
			}
		} else if v := lanCollab(s).sessionPanel; activeRight == "room" && v != nil && v.pid == p.ID && !v.withAssistant {
			// Focus the handoff by default. The private assistant is still
			// available on demand without unmounting the session or draft.
			ui.Dynamic(func() {
				if v.redraw != nil {
					_ = v.redraw.Get()
				}
				s.renderTaskWorkspace(v, cfg, true)
			})
		} else {
			ui.Row().Key("cp-split").Style(
				style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
			).Children(func() {
				// LEFT PANE: 项目助手
				s.renderClaudeProjectMainChatPane(p, cfg, coordRec, threadsList, false)

				// 1px vertical divider
				ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(theme.Line), style.NoShrink(true))

				// RIGHT PANE: 任务 | 文件 | [讨论] | [案卷/看板]
				s.renderClaudeProjectRightPane(p, dm, rc, cfg, threadsList, rightTabs, collab, isTeam, selectRightTab)
			})
		}

		// 3. Top-Right ⋯ More Menu Popover
		if st.moreMenuOpen {
			s.cockpitPopScrim("cp-more-scrim")
			s.renderProjectMorePopover(p, cfg, hasModule, inCard, selectRightTab, archiveNow)
		}

		// 4. Project Settings & Unified Share Modal Overlays
		if st.settingsOpen {
			s.renderClaudeProjectSettingsModal(p, cfg, leaveArchivedOrDeleted)
		}
		s.renderProjectLANShareModal(p)
	})
}

func (s *Shell) renderProjectTabPill(key, label string, badge int, alert, isOn bool, onClick func()) {
	accent := s.consoleAccent()
	bg, fg := style.Transparent, theme.Ink2
	fw := style.Weight(500)
	if isOn {
		bg, fg = theme.SecContainer, theme.OnSecContainer
		fw = 600
	}
	ui.Row().Key(key).Style(
		style.Height(28), style.Padding(0, 10), style.Radius(999), style.Gap(5),
		style.Align(style.Center), style.Background(bg),
		style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
		if badge > 0 {
			bBg, bFg := theme.SurfaceContainer, theme.Ink2
			if alert {
				bBg, bFg = theme.WaitBg, theme.WaitFg
			} else if isOn {
				bBg, bFg = accent.Primary, accent.OnPrimary
			}
			ui.Box().Style(style.Padding(0, 6), style.Radius(999), style.Background(bBg)).Children(func() {
				ui.Text(fmt.Sprint(badge)).Style(style.Font(mono), style.FontSize(10), style.FontWeight(600), style.TextColor(bFg))
			})
		}
	}).OnClick(onClick)
}

func (s *Shell) renderProjectMorePopover(
	p memory.ProjectMeta,
	cfg ClaudeProjectConfig,
	hasModule, inCard bool,
	selectRightTab func(string),
	archiveNow func(),
) {
	st := cpUI(s)
	menuRow := func(key, label string, fg style.Color, action func()) {
		ui.Row().Key(key).Style(
			style.Height(34), style.Width(style.Fill), style.Padding(0, 12), style.Radius(10),
			style.Align(style.Center), style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(label).Children(func() {
			ui.Text(label).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
		}).OnClick(action)
	}

	ui.Column().Key("cp-more-pop").Role(ui.RoleMenu).Label(s.tr("项目更多操作", "Project menu")).Style(
		style.Position(style.Absolute), style.Top(46), style.Right(16), style.Width(216), style.ZIndex(45),
		style.Padding(6), style.Gap(2), style.Radius(14),
		style.Background(theme.SurfaceContainer), style.BorderWidth(1), style.BorderColor(theme.Outline),
		style.Shadow(theme.PopShadow),
	).OnClick(func() {}).Children(func() {
		menuRow("cp-m-settings", s.tr("项目设置", "Project Settings"), theme.Ink, func() {
			st.moreMenuOpen = false
			s.openClaudeProjectSettings(p)
		})
		menuRow("cp-m-wb", s.tr("打开代码工作台 ↗", "Open Workbench ↗"), theme.Ink, func() {
			st.moreMenuOpen = false
			s.OpenOrResumeProjectWorkbench(p)
		})
		if !inCard {
			menuRow("cp-m-tearout", s.tr("在小窗中打开 ↗", "Open in Floating Window ↗"), theme.Ink, func() {
				st.moreMenuOpen = false
				_, _ = s.TearOutSurface("project:" + p.ID)
			})
		}
		if !hasModule && !s.projectHasLegacyBoardData(p) {
			boardLbl := s.tr("添加看板", "Add Board")
			if cfg.BoardEnabled {
				boardLbl = s.tr("隐藏看板", "Hide Board")
			}
			menuRow("cp-m-board", boardLbl, theme.Ink, func() {
				next := !cfg.BoardEnabled
				_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
					c.BoardEnabled = next
				})
				st.moreMenuOpen = false
				if next {
					selectRightTab("board")
				} else if st.rightTab == "board" {
					selectRightTab("tasks")
				} else {
					s.invalidate()
				}
			})
		}
		if s.isLoopsEnabled() {
			loopsLbl := s.tr("添加 Loops", "Add Loops")
			if cfg.LoopsEnabled {
				loopsLbl = s.tr("隐藏 Loops", "Hide Loops")
			}
			menuRow("cp-m-loops", loopsLbl, theme.Ink, func() {
				next := !cfg.LoopsEnabled
				_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
					c.LoopsEnabled = next
				})
				st.moreMenuOpen = false
				if next {
					selectRightTab("loops")
				} else if st.rightTab == "loops" {
					selectRightTab("tasks")
				} else {
					s.invalidate()
				}
			})
		}
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Margin(4, 4), style.Background(theme.Line))
		menuRow("cp-m-archive", s.tr("归档项目", "Archive Project"), theme.Ink2, archiveNow)
	})
}

// ==================== LEFT PANE: 项目助手 ====================

func (s *Shell) renderClaudeProjectMainChatPane(
	p memory.ProjectMeta,
	cfg ClaudeProjectConfig,
	coordRec *SessionRecord,
	threadsList mcpserver.ProjectThreadListResult,
	compact bool,
) {
	accent := s.consoleAccent()
	st := cpUI(s)
	team := project.TeamProjectID(p.ID)
	shared := s.projectShouldShowRoomTab(p)
	coordID := cfg.CoordinatorSessionID
	if coordRec != nil {
		coordID = coordRec.ID
	}
	msgs := s.sessionMsgsLocked(coordID)
	running := s.isSessionRunningLocked(coordID)
	effModel, effThink := s.wbEffectiveModelThinking(coordRec)

	minW := float32(340)
	if compact {
		minW = 0
	}

	ui.Column().Key("cp-left-main").Style(
		style.Grow(11), style.MinWidth(minW), style.Height(style.Fill), style.MinHeight(0),
		style.Background(theme.Surface), style.Position(style.Relative),
	).Children(func() {
		// Sub-header: 项目助手 + model chip + "+ 新任务"
		ui.Row().Key("cp-main-hdr").Style(
			style.Height(38), style.Padding(0, 18), style.Align(style.Center), style.Gap(8), style.NoShrink(true),
		).Children(func() {
			ui.Text(s.tr("项目助手", "Project Assistant")).Style(
				style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2),
			)
			if shared {
				ui.Text(s.tr("仅你自己可见", "Private to you")).Style(
					style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true),
				)
			}
			s.coordinatorModelChip(effModel, effThink)
			ui.Spacer()
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		// Conversation ScrollView
		sv := ui.ScrollView().Key("cp-coord-sv-"+coordID).TrackScroll(st.coordScroll).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		)
		var inner ui.Element
		sv.Children(func() {
			inner = ui.Column().Style(
				style.Width(style.Fill), style.MaxWidth(720), style.Margin(0, style.AutoMargin),
				style.Padding(18, 20, 24, 20), style.Gap(16),
			)
			inner.Children(func() {
				if len(msgs) == 0 {
					s.renderClaudeProjectMainEmptyState(p, cfg, team)
				} else {
					for i, m := range msgs {
						if m == nil || m.role == roleStep {
							continue
						}
						if m.role == roleAgent && m.provisional && m.done {
							continue
						}
						s.renderClaudeProjectMessageItem(fmt.Sprintf("cpm-%d-%d", m.id, i), m)
					}
				}

				if running {
					ui.Row().Key("cp-coord-running").Style(style.Gap(8), style.Align(style.Center), style.Padding(4, 2)).Children(func() {
						theme.Mark(4.5, true, ui.Current().Now())
						ui.Text(s.tr("项目助手正在处理…", "Project Assistant is working…")).Style(
							style.Font(mono), style.FontSize(12), style.TextColor(theme.Ink3),
						)
					})
				}

				// Proactive "等你决定" card right inside chat
				if len(threadsList.Waiting) > 0 {
					s.renderClaudeProjectNeedsYouCard(p.ID, threadsList.Waiting)
				}
			})
		})

		svSz := sv.Size()
		inSz := inner.Size()
		msgCnt := len(msgs)
		ui.Effect(func() {
			sh := svSz.Get().Height
			ih := inSz.Get().Height
			if sh > 0 && ih > sh && (msgCnt > 0 || running) {
				st.coordScroll.ScrollTo(0, math.MaxFloat32)
			}
		})

		// Local folder chooser modal
		if st.localDirOpen && !team {
			closeLocalDir := func() {
				st.localDirOpen = false
				s.invalidate()
			}
			s.consoleModalDialog("cp-localdir-bar", s.tr("绑定本地工作目录", "Bind Local Folder"),
				s.tr("选择此项目可直接访问的本地目录，后续任务无需重复询问权限。", "Choose a local folder this project can access directly."),
				460, closeLocalDir, func() {
					applyFolder := func() {
						dir := strings.TrimSpace(s.strSig("cp:localdir", &st.localDirDraft).Peek())
						if dir != "" {
							exp := expandHomeTilde(dir)
							if fi, err := os.Stat(exp); err != nil || !fi.IsDir() {
								s.viewsSetNotice(s.tr("目录不存在：", "Folder not found: ") + dir)
								return
							}
							_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
								c.ActiveLocalFolder = exp
								if !slices.Contains(c.Environment.TrustedFolders, exp) {
									c.Environment.TrustedFolders = append(c.Environment.TrustedFolders, exp)
								}
							})
						} else {
							_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
								c.ActiveLocalFolder = ""
							})
						}
						st.localDirOpen = false
						s.invalidate()
					}
					s.bindInput("cp:localdir", &st.localDirDraft, nil).
						Placeholder(s.tr("例如 ~/Downloads 或 ~/Documents/my-repo（留空清除）", "e.g. ~/Downloads or ~/code/repo")).
						OnSubmit(applyFolder).Key("cp-localdir-in").Style(style.Width(style.Fill), s.consoleInputStyle())
					modalFooter(func() {
						s.consoleQuietBtn("cp-localdir-cancel", s.tr("取消", "Cancel"), closeLocalDir)
						s.consolePrimaryBtn("cp-localdir-save", s.tr("绑定目录", "Bind Folder"), applyFolder)
					})
				})
		}

		// Bottom Composer
		draftKey := "cp:coord:in:" + p.ID
		curDraft := st.coordDrafts[p.ID]
		inSig := s.strSig(draftKey, &curDraft)

		setDraft := func(txt string) {
			inSig.Set(txt)
			st.coordDrafts[p.ID] = txt
		}
		btw := st.coordBtwMode[p.ID]
		setBtw := func(on bool) {
			st.coordBtwMode[p.ID] = on
			st.coordFocusSig.Set(true)
			s.invalidate()
		}

		submitCoord := func(steer bool) {
			txt := strings.TrimSpace(inSig.Peek())
			imgs, files := s.pendingAttachments(coordID)
			media := promptMedia{imgs: imgs, files: files}
			spinOff := btw
			if isBtwCommand(txt) {
				txt, spinOff = strings.TrimSpace(txt[4:]), true
				if txt == "" && media.empty() {
					setDraft("")
					setBtw(true)
					return
				}
			} else if handled, fb := s.TryHandleProjectCoordinatorCommand(p.ID, txt); handled {
				if fb != "" {
					s.viewsSetNotice(fb)
				}
				setDraft("")
				s.invalidate()
				return
			}
			if txt == "" && media.empty() {
				return
			}
			typed := txt
			if txt == "" {
				txt = media.defaultText(s)
			}
			if spinOff {
				fb, err := s.spawnBtwThread(p.ID, txt, media)
				s.viewsSetNotice(fb)
				if err != nil {
					s.consoleToast(fb)
					setDraft(typed)
					setBtw(true)
					return
				}
				st.coordBtwMode[p.ID] = false
				if st.openThreadID == "" {
					st.rightTab = "tasks"
					st.visitedTabs[p.ID] = "tasks"
				}
			} else if err := s.sendToProjectCoordinator(p.ID, txt, steer, media); err != nil {
				s.viewsSetNotice(err.Error())
				s.invalidate()
				return
			}
			setDraft("")
			if !media.empty() {
				s.setPendingAttachments(coordID, nil, nil)
			}
			st.coordScroll.ScrollTo(0, math.MaxFloat32)
			s.invalidate()
		}

		compWrap := ui.Column().Key("cp-comp-wrap")
		compSize := compWrap.Size()
		compWrap.Style(
			style.Width(style.Fill), style.MaxWidth(720), style.Margin(0, style.AutoMargin),
			style.Padding(6, 18, 14, 18), style.Gap(4), style.NoShrink(true),
		).Children(func() {
			ui.Column().Key("cp-comp-card").Style(
				style.Padding(10, 12, 8, 14), style.Radius(18), style.Gap(6),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1),
				style.Dynamic(func() style.Attr {
					_ = s.themeSig().Get()
					if st.coordFocusSig.Get() {
						return style.BorderColor(accent.Primary)
					}
					return style.BorderColor(theme.Outline)
				}),
			).Children(func() {
				s.sessionPendingStrip("cp-coord", coordID)
				placeholder := s.tr("想推进什么？直接说就行…", "What would you like to move forward?")
				if btw {
					placeholder = s.tr("输入要放到后台单独做的任务，回车立即开始（Esc 取消）…", "Describe a background task — Enter to start (Esc to cancel)…")
				}
				keepInput := s.keepCockpitInput(&st.coordInput, st.coordFocusSig, coordID)
				coordTA := ui.TextArea(inSig).Lines(1, 5).Placeholder(placeholder).OnPaste(func(text string) bool {
					return s.TryPasteComposerAttachmentForSession(coordID, text)
				}).OnChange(func() {
					st.coordDrafts[p.ID] = inSig.Peek()
				}).OnTextKey(func(k ui.TextKey) bool {
					switch {
					case k.Key == ui.KeyEnter && (k.Mods == 0 || k.Mods == ui.Cmd):
						inSig.Set(k.Text())
						submitCoord(k.Mods == ui.Cmd)
						k.SetText(inSig.Peek())
						return true
					case btw && k.Mods == 0 && (k.Key == ui.KeyEscape || k.Key == ui.KeyBackspace && k.Text() == ""):
						setBtw(false)
						return true
					}
					return false
				})
				coordTA.Key("cp-coord-ta-"+coordID).Style(
					style.Width(style.Fill), style.MinHeight(32), style.FontSize(13), style.LineHeight(1.45),
					style.Background(style.Transparent), style.BorderWidth(0), style.Padding(2, 0),
				)
				keepInput(coordTA)

				// Bottom toolbar inside Project Assistant composer
				ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
					s.sessionUploadButton("cp-coord-upload", 24, coordID)
					if !team {
						folderLbl := s.tr("💻 选择本地目录", "💻 Local folder")
						folderBg, folderFg := theme.SurfaceLow, theme.Ink2
						if strings.TrimSpace(cfg.ActiveLocalFolder) != "" {
							folderLbl = "💻 " + filepath.Base(cfg.ActiveLocalFolder)
							folderBg, folderFg = theme.SecContainer, theme.OnSecContainer
						}
						ui.Box().Key("cp-folder-pill").Style(
							style.Height(24), style.Padding(0, 9), style.Radius(999),
							style.Background(folderBg), style.Hover(style.Background(theme.SurfaceHigh)),
							style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(folderLbl).Children(func() {
							ui.Text(folderLbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(folderFg), style.SingleLine(true))
						}).OnClick(func() {
							st.localDirOpen = !st.localDirOpen
							if st.localDirOpen {
								s.setStr("cp:localdir", &st.localDirDraft, cfg.ActiveLocalFolder)
							}
							s.invalidate()
						})
					}

					// Plain-Chinese background side-task toggle ("后台单独做")
					btwLbl, btwBg, btwFg := s.tr("后台单独做", "Run in Background"), theme.SurfaceLow, theme.Ink2
					btwTip := s.tr("把下一条消息作为独立后台任务并行执行，不打断当前对话", "Run your next message as an independent background task")
					if btw {
						btwLbl, btwBg, btwFg = s.tr("↗ 后台单独做 ×", "↗ Background Task ×"), theme.SecContainer, theme.OnSecContainer
						btwTip = s.tr("取消后台单独做 (Esc)", "Cancel background task mode (Esc)")
					}
					ui.Box().Key("cp-btw-chip").KeepFocus().Style(
						style.Height(24), style.Padding(0, 9), style.Radius(999),
						style.Background(btwBg), style.Hover(style.Background(theme.SurfaceHigh)),
						style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(btwLbl).Tooltip(btwTip).Children(func() {
						ui.Text(btwLbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(btwFg), style.SingleLine(true))
					}).OnClick(func() {
						if cur := strings.TrimSpace(inSig.Peek()); !btw && isBtwCommand(cur) {
							setDraft(strings.TrimSpace(cur[4:]))
						}
						setBtw(!btw)
					})
					s.permissionChip(permAtCoord, coordID, nil)

					ui.Spacer()

					if running {
						s.consoleQuietBtn("cp-coord-stop", s.tr("停止", "Stop"), func() {
							_, _ = s.StopChatSession(context.Background(), coordID)
						})
					}
					ui.Dynamic(func() {
						imgs, files := s.pendingAttachments(coordID)
						hasTxt := strings.TrimSpace(inSig.Get()) != "" || len(imgs)+len(files) > 0
						btnBg, btnFg := theme.SurfaceContainer, theme.Ink3
						if hasTxt {
							btnBg, btnFg = accent.Primary, accent.OnPrimary
						}
						lbl := s.tr("发送", "Send")
						if btw {
							lbl = s.tr("开始任务", "Start Task")
						} else if running && hasTxt {
							lbl = s.tr("排队", "Queue")
						}
						ui.Box().Key("cp-coord-send").Style(
							style.Height(28), style.Padding(0, 14), style.Radius(999),
							style.Background(btnBg), style.Align(style.Center), style.Justify(style.Center),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(lbl).Children(func() {
							ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(btnFg))
						}).OnClick(func() {
							submitCoord(false)
						})
					})
				})
			})
		})

		if s.permPopOpen(permAtCoord) {
			s.cockpitPopScrim("cp-main-scrim")
			s.permissionPopover(permAtCoord, coordID, cockpitPopAbove(compSize))
		}
		if st.coordModelOpen {
			s.cockpitPopScrim("cp-main-scrim")
			s.coordinatorModelPopover(p.ID, effModel, effThink)
		}
	})
}

func (s *Shell) renderClaudeProjectMainEmptyState(p memory.ProjectMeta, cfg ClaudeProjectConfig, team bool) {
	st := cpUI(s)
	ui.Column().Key("cp-empty-greeting").Style(
		style.Padding(24, 8, 12, 8), style.Gap(12),
	).Children(func() {
		ui.Text(fmt.Sprintf(s.tr("围绕「%s」，想先推进哪一步？", "Ready to work on %s"), p.Title)).
			Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
		if strings.TrimSpace(cfg.InitialGoal) != "" {
			ui.Text(cfg.InitialGoal).Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink2))
		} else if strings.TrimSpace(p.Description) != "" {
			ui.Text(p.Description).Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink2))
		}
		ui.Text(s.tr(
			"• 在下方直接发消息：项目助手会结合右侧「文件」中的资料帮你推进，产出自动归档；\n• 耗时或要同时跑几件事：点下方「+ 后台新任务」或输入框里的「后台单独做」，在右侧「任务」独立跟踪进度。",
			"• Chat directly below to plan and produce deliverables into Files;\n• For long or parallel work, click '+ Background task' or 'Run in Background' and track progress under Tasks.",
		)).Style(style.FontSize(12), style.LineHeight(1.58), style.TextColor(theme.Ink3))

		ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
			chip := func(key, label string, action func()) {
				ui.Row().Key(key).Style(
					style.Height(32), style.Padding(0, 13), style.Radius(999), style.Align(style.Center),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(label).Children(func() {
					ui.Text(label).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink))
				}).OnClick(action)
			}
			chip("cp-st-plan", s.tr("拆解执行计划", "Make a plan"), func() {
				_ = s.SendToProjectCoordinator(p.ID, s.tr("帮我为这个项目制定一个清晰的执行计划，并列出第一步要做的事。", "Work out a clear execution plan for this project and outline step 1."), false)
			})
			chip("cp-st-recent", s.tr("盘点当前进展", "Review progress"), func() {
				_ = s.SendToProjectCoordinator(p.ID, s.tr("盘点一下当前项目的文件、资料与任务进展，告诉我接下来最优先处理什么。", "Review current project files and tasks, and tell me what to tackle next."), false)
			})
			chip("cp-st-spawn", s.tr("+ 后台新任务", "+ Background task"), func() {
				st.rightTab = "tasks"
				st.visitedTabs[p.ID] = "tasks"
				st.openThreadID = ""
				st.newThreadOpen = true
				s.projectTabSetter(p.ID)("tasks")
				s.invalidate()
			})
			if !team {
				chip("cp-st-repo", s.tr("绑定代码目录", "Bind folder"), func() {
					st.settingsTab = "environment"
					s.openClaudeProjectSettings(p)
				})
			}
		})
	})
}

func (s *Shell) renderClaudeProjectNeedsYouCard(projectID string, waiting []mcpserver.ProjectThreadItem) {
	accent := s.consoleAccent()
	st := cpUI(s)
	ui.Column().Key("cp-needs-you-card").Style(
		style.Width(style.Fill), style.Padding(12, 14), style.Radius(14), style.Gap(8),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(999), style.Background(theme.WaitFg))
			ui.Text(fmt.Sprintf(s.tr("等你决定 (%d)", "Needs you (%d)"), len(waiting))).
				Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
		})
		for _, it := range waiting {
			it := it
			openTask := func() {
				st.rightTab = "tasks"
				st.visitedTabs[projectID] = "tasks"
				st.cardTabs[projectID] = "tasks"
				st.openThreadID = it.SessionID
				s.projectTabSetter(projectID)("tasks")
				s.invalidate()
			}
			ui.Row().Key("cp-ny-"+it.SessionID).Style(
				style.Padding(8, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(it.Title).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(targetEmoji(it.Target)+" "+it.Title).Style(
						style.FontSize(12.5), style.FontWeight(600), style.TextColor(accent.Primary), style.SingleLine(true),
					)
					reason := it.WaitReason
					if reason == "" {
						reason = it.LastSummary
					}
					if reason != "" {
						ui.Text(reason).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.SingleLine(true))
					}
				})
				s.consoleQuietBtn("cp-ny-open-"+it.SessionID, s.tr("去处理 →", "Review →"), openTask)
			}).OnClick(openTask)
		}
	})
}

func (s *Shell) renderClaudeProjectMessageItem(key string, m *message) {
	accent := s.consoleAccent()
	if m.confirm != nil {
		s.consoleConfirmCard(m)
		return
	}
	switch m.role {
	case roleUser:
		ui.Row().Key(key).Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
			ui.Column().Style(
				style.MaxWidth(520), style.Padding(9, 14), style.Radius(16), style.Gap(6),
				style.Background(accent.Container),
			).Children(func() {
				ui.Text(m.text).Style(style.FontSize(13), style.LineHeight(1.48), style.TextColor(accent.OnContainer))
				s.projectMessageParts(m)
			})
		})
	case roleNotice:
		fg := theme.Ink2
		bg := theme.SurfaceLow
		if m.isErr {
			fg = theme.ErrFg
			bg = theme.ErrBg
		}
		ui.Box().Key(key).Style(
			style.Padding(7, 12), style.Radius(10), style.Background(bg),
		).Children(func() {
			ui.Text(m.text).Style(style.FontSize(11.5), style.TextColor(fg))
		})
	default:
		txt := strings.TrimSpace(m.text)
		if txt == "" && len(m.parts) == 0 {
			return
		}
		if txt != "" && !m.done {
			txt += " ▍"
		}
		ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(4)).Children(func() {
			if txt != "" {
				markdown.View(txt, s.markdownOptsForSurface(s.activeSessID(), m, s.wbMarkdownOpts(), widgetSurfaceSummary))
			}
			s.projectMessageParts(m)
		})
	}
}

func targetEmoji(target string) string {
	if target == ProjTargetCloud {
		return "☁️"
	}
	return "💻"
}

// ==================== RIGHT PANE: 任务 | 文件 | [讨论] | [案卷/看板] ====================

func (s *Shell) renderClaudeProjectRightPane(
	p memory.ProjectMeta,
	dm consoleDomainModule,
	rc moduleRenderCtx,
	cfg ClaudeProjectConfig,
	threadsList mcpserver.ProjectThreadListResult,
	rightTabs []projectRightTabSpec,
	collab collabData,
	isTeam bool,
	selectRightTab func(string),
) {
	st := cpUI(s)
	ui.Column().Key("cp-right-pane").Style(
		style.Grow(10), style.MinWidth(320), style.Height(style.Fill), style.MinHeight(0),
		style.Background(theme.SurfaceLow),
	).Children(func() {
		ui.Row().Key("cp-right-tabs").Style(
			style.Height(38), style.Padding(0, 12), style.Align(style.Center), style.Gap(4),
			style.Background(theme.Surface), style.NoShrink(true),
		).Children(func() {
			for _, tb := range rightTabs {
				tb := tb
				s.renderProjectTabPill("cp-rtab-"+tb.ID, tb.Label, tb.Badge, tb.Alert, st.rightTab == tb.ID, func() {
					selectRightTab(tb.ID)
				})
			}
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		s.renderClaudeProjectRightBody(p, dm, rc, cfg, threadsList, collab, isTeam)
	})
}

func (s *Shell) renderClaudeProjectRightBody(
	p memory.ProjectMeta,
	dm consoleDomainModule,
	rc moduleRenderCtx,
	cfg ClaudeProjectConfig,
	threadsList mcpserver.ProjectThreadListResult,
	collab collabData,
	isTeam bool,
) {
	st := cpUI(s)
	switch st.rightTab {
	case "files":
		s.renderClaudeProjectFilesTab(p, cfg)
	case "room":
		s.renderClaudeProjectRoomTab(p, cfg)
	case "loops":
		s.renderClaudeProjectLoopsTab(p)
	case "module", "board":
		sv := ui.ScrollView().Key("cp-biz-sv-"+p.ID+"-"+st.rightTab).TrackScroll(s.consoleScrollState("cp-biz:"+p.ID)).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		)
		sv.Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(14, 14, 28, 14), style.Gap(12)).Children(func() {
				s.consoleRenderBusinessSlot(p, dm, rc)
			})
		})
	default:
		if st.openThreadID != "" {
			s.renderClaudeProjectThreadDrillDown(p, cfg, st.openThreadID)
		} else {
			s.renderClaudeProjectThreadsBoard(p, cfg, threadsList, collab, isTeam)
		}
	}
}

func (s *Shell) renderClaudeProjectThreadsBoard(
	p memory.ProjectMeta,
	cfg ClaudeProjectConfig,
	list mcpserver.ProjectThreadListResult,
	collab collabData,
	isTeam bool,
) {
	accent := s.consoleAccent()
	st := cpUI(s)
	schedules := s.projectSchedulesFor(p.ID)

	sv := ui.ScrollView().Key("cp-threads-sv").TrackScroll(s.consoleScrollState("cp-threads:"+p.ID)).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
	)
	sv.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(12, 14, 24, 14), style.Gap(12)).Children(func() {
			// Search & Action toolbar
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				s.bindInput("cp:th:search", &st.threadSearch, func(string) { s.invalidate() }).
					Placeholder(s.tr("搜索任务…", "Search tasks…")).
					Key("cp-th-search").Style(style.Grow(1), s.consoleInputStyle())
				filterLbl := s.tr("含已完成", "Show Done")
				if st.showResolved {
					filterLbl = s.tr("仅看活跃", "Active Only")
				}
				s.consoleQuietBtn("cp-th-resolved-tog", filterLbl, func() {
					st.showResolved = !st.showResolved
					s.invalidate()
				})
				s.consolePrimaryBtn("cp-th-new-btn", s.tr("+ 新任务", "+ Task"), func() {
					st.newThreadOpen = true
					s.invalidate()
				})
			})

			// New Background Task modal dialog
			if st.newThreadOpen {
				closeNewThread := func() {
					st.newThreadOpen = false
					s.invalidate()
				}
				s.consoleModalDialog("cp-new-th-card", s.tr("新建后台任务", "New Background Task"),
					s.tr("任务在后台独立执行，完成后自动向左侧项目助手汇报。", "Runs independently in the background and reports back to Project Assistant."),
					500, closeNewThread, func() {
						modalFieldLabel(s.tr("任务名称", "Title"))
						s.bindInput("cp:newth:title", &st.newThreadTitle, nil).
							Placeholder(s.tr("任务名称（可选，留空自动提取）", "Task title (optional)")).
							Key("cp-newth-title").Style(style.Width(style.Fill), s.consoleInputStyle())
						modalFieldLabel(s.tr("要做什么", "What to do"))
						s.bindArea("cp:newth:prompt", &st.newThreadPrompt, nil).Lines(2, 5).
							Placeholder(s.tr("描述要独立并行完成的任务…", "Describe the task…")).
							Key("cp-newth-prompt").Style(modalAreaStyle())
						targets, picked := s.newThreadTargets(p.ID, st.newThreadTarget)
						modalFieldLabel(s.tr("运行位置", "Run on"))
						ui.Row().Style(style.Width(style.Fill)).Children(func() {
							tabs := make([]sgTab, 0, len(targets))
							for _, opt := range targets {
								tabs = append(tabs, sgTab{ID: opt.id, Label: opt.lbl})
							}
							sgTabStrip("cp-nt-tgt", tabs, picked, false, func(id string) {
								st.newThreadTarget = id
								s.invalidate()
							})
						})
						modalFooter(func() {
							s.consoleQuietBtn("cp-nt-cancel", s.tr("取消", "Cancel"), closeNewThread)
							s.consolePrimaryBtn("cp-nt-submit", s.tr("开始任务", "Start Task"), func() {
								pr := strings.TrimSpace(s.strSig("cp:newth:prompt", &st.newThreadPrompt).Peek())
								ti := strings.TrimSpace(s.strSig("cp:newth:title", &st.newThreadTitle).Peek())
								if pr == "" {
									s.viewsSetNotice(s.tr("请输入任务内容", "Please enter a task description"))
									return
								}
								item, err := s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
									ProjectID: p.ID,
									Title:     ti,
									Prompt:    pr,
									Target:    picked,
								})
								if err != nil {
									s.viewsSetNotice(err.Error())
									return
								}
								s.setStr("cp:newth:title", &st.newThreadTitle, "")
								s.setStr("cp:newth:prompt", &st.newThreadPrompt, "")
								st.newThreadOpen = false
								st.openThreadID = item.SessionID
								s.invalidate()
							})
						})
					})
			}

			// New Scheduled Task modal dialog (merged into 任务 tab)
			if st.schedNewOpen {
				closeSched := func() {
					st.schedNewOpen = false
					s.invalidate()
				}
				s.consoleModalDialog("cp-sched-form", s.tr("新建项目定时任务", "New Project Schedule"),
					s.tr("每天到点在项目后台自动执行一次。", "Runs automatically once a day in the background."),
					480, closeSched, func() {
						s.bindInput("cp:sched:title", &st.schedTitle, nil).
							Placeholder(s.tr("定时任务标题（如：每日竞品动态巡检）", "Task title")).
							Key("cp-sched-title").Style(style.Width(style.Fill), s.consoleInputStyle())
						s.bindInput("cp:sched:spec", &st.schedSpec, nil).
							Placeholder(s.tr("每日触发时间 HH:MM（如 09:00）", "Daily HH:MM (e.g. 09:00)")).
							Key("cp-sched-spec").Style(style.Width(style.Fill), s.consoleInputStyle())
						s.bindArea("cp:sched:prompt", &st.schedPrompt, nil).Lines(2, 4).
							Placeholder(s.tr("每次触发时自动执行的指令…", "Prompt to execute…")).
							Key("cp-sched-prompt").Style(modalAreaStyle())
						modalFooter(func() {
							s.consoleQuietBtn("cp-sched-cancel", s.tr("取消", "Cancel"), closeSched)
							s.consolePrimaryBtn("cp-sched-save", s.tr("保存定时任务", "Create"), func() {
								if s.data == nil || s.data.Schedules == nil {
									return
								}
								ti := strings.TrimSpace(s.strSig("cp:sched:title", &st.schedTitle).Peek())
								sp := strings.TrimSpace(s.strSig("cp:sched:spec", &st.schedSpec).Peek())
								pr := strings.TrimSpace(s.strSig("cp:sched:prompt", &st.schedPrompt).Peek())
								if ti == "" || pr == "" {
									return
								}
								if sp == "" {
									sp = "09:00"
								}
								_, err := s.data.Schedules.Add(apps.NewSchedule{
									Title:           ti,
									Kind:            apps.ScheduleKind("cron"),
									CronExpr:        toCronExpr(sp),
									Action:          apps.ActionPrompt,
									Prompt:          "[project:" + p.ID + "] " + pr,
									TargetSession:   "proj-coord-" + p.ID,
									MountedProjects: []string{p.ID},
								})
								if err != nil {
									s.viewsSetNotice(err.Error())
									return
								}
								s.setStr("cp:sched:title", &st.schedTitle, "")
								s.setStr("cp:sched:prompt", &st.schedPrompt, "")
								st.schedNewOpen = false
								s.invalidate()
							})
						})
					})
			}

			// 1. Pending Team Proposals (only shown when non-empty)
			if isTeam && len(collab.props) > 0 {
				s.collabProposalsCard(p, collab)
			}

			// 2. Active Team Division-of-Labor Claims (hidden when empty!)
			s.renderWorkClaimsCard(p)

			// 3. Background Task Buckets
			query := strings.ToLower(strings.TrimSpace(st.threadSearch))
			filterItems := func(src []mcpserver.ProjectThreadItem) []mcpserver.ProjectThreadItem {
				if query == "" {
					return src
				}
				var out []mcpserver.ProjectThreadItem
				for _, it := range src {
					if strings.Contains(strings.ToLower(it.Title), query) ||
						strings.Contains(strings.ToLower(it.LastSummary), query) ||
						strings.Contains(strings.ToLower(it.WaitReason), query) {
						out = append(out, it)
					}
				}
				return out
			}

			waiting := filterItems(list.Waiting)
			working := filterItems(list.Working)
			idle := filterItems(list.Idle)
			resolved := filterItems(list.Resolved)

			if len(waiting) == 0 && len(working) == 0 && len(idle) == 0 && (!st.showResolved || len(resolved) == 0) {
				ui.Column().Key("cp-th-empty").Style(
					style.Width(style.Fill), style.Padding(28, 18), style.Align(style.Center), style.Gap(8),
					style.Radius(14), style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
				).Children(func() {
					ui.Text(s.tr("还没有后台任务", "No background tasks yet")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("需要并行推进或耗时较长的事，点右上角「+ 新任务」，或在左侧输入框点「后台单独做」。", "Use '+ Task' or 'Run in Background' for parallel or long-running tasks.")).
						Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
				})
			} else {
				renderGroup := func(groupKey, heading string, dotColor style.Color, items []mcpserver.ProjectThreadItem) {
					if len(items) == 0 {
						return
					}
					ui.Column().Key("cp-grp-"+groupKey).Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Padding(2, 2)).Children(func() {
							ui.Box().Style(style.Width(7), style.Height(7), style.Radius(999), style.Background(dotColor))
							ui.Text(fmt.Sprintf("%s · %d", heading, len(items))).Style(
								style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2),
							)
						})
						for _, it := range items {
							it := it
							ui.Column().Key("cp-th-row-"+it.SessionID).Style(
								style.Width(style.Fill), style.Padding(10, 12), style.Radius(12), style.Gap(5),
								style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
								style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(it.Title).Children(func() {
								ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
									ui.Text(targetEmoji(it.Target)).Style(style.FontSize(12))
									ui.Text(it.Title).Style(
										style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink),
										style.Grow(1), style.MinWidth(0), style.SingleLine(true),
									)
									if it.QueuedForDevice != "" {
										s.consolePill(s.tr("⏸ 等待本机唤醒", "⏸ Queued"), theme.WaitBg, theme.WaitFg)
									}
								})
								sub := it.WaitReason
								if sub == "" {
									sub = it.LastSummary
								}
								if sub == "" && it.Status == ProjThreadWorking {
									sub = s.tr("正在后台执行…", "Running in background…")
								}
								if sub != "" {
									ui.Text(sub).Style(style.FontSize(11.5), style.LineHeight(1.42), style.TextColor(theme.Ink2))
								}

								ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Padding(2, 0, 0, 0)).Children(func() {
									targetTxt := s.tr("本机", "Local")
									if it.Target == ProjTargetCloud {
										targetTxt = s.tr("云端", "Cloud")
									}
									ui.Text(fmt.Sprintf(s.tr("%s · %d 条消息", "%s · %d msgs"), targetTxt, it.MsgCount)).Style(
										style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3),
									)
									ui.Spacer()
									if it.Status == ProjThreadWaiting && it.QueuedForDevice == "" {
										s.consoleTintedBtn("cp-th-app-"+it.SessionID, s.tr("批准继续", "Approve"), func() {
											s.sendToThreadFromUI(p.ID, it.SessionID, "approve")
										})
									}
									if it.Status == ProjThreadWorking {
										s.consoleQuietBtn("cp-th-stop-"+it.SessionID, s.tr("停止", "Stop"), func() {
											_, _ = s.StopChatSession(context.Background(), it.SessionID)
										})
									}
									if it.Status != ProjThreadResolved && it.Status != ProjThreadWorking {
										s.consoleQuietBtn("cp-th-snooze-"+it.SessionID, s.tr("稍后提醒", "Snooze"), func() {
											_, _ = s.SetProjectThreadStatus(context.Background(), mcpserver.ProjectThreadStatusRequest{
												ProjectID:     p.ID,
												SessionID:     it.SessionID,
												SnoozeMinutes: 30,
											})
											s.viewsSetNotice(s.tr("已推迟 30 分钟后再次提醒：", "Snoozed for 30m: ") + it.Title)
										})
										s.consoleQuietBtn("cp-th-res-"+it.SessionID, s.tr("✓ 完成", "✓ Done"), func() {
											_, _ = s.SetProjectThreadStatus(context.Background(), mcpserver.ProjectThreadStatusRequest{
												ProjectID: p.ID,
												SessionID: it.SessionID,
												Status:    ProjThreadResolved,
											})
										})
									}
									if it.Status == ProjThreadResolved {
										s.consoleQuietBtn("cp-th-reopen-"+it.SessionID, s.tr("重新打开", "Reopen"), func() {
											_, _ = s.SetProjectThreadStatus(context.Background(), mcpserver.ProjectThreadStatusRequest{
												ProjectID: p.ID,
												SessionID: it.SessionID,
												Status:    ProjThreadIdle,
											})
										})
									}
								})
							}).OnClick(func() {
								st.openThreadID = it.SessionID
								s.invalidate()
							})
						}
					})
				}

				renderGroup("waiting", s.tr("等你决定", "Needs you"), theme.WaitFg, waiting)
				renderGroup("working", s.tr("进行中", "Running"), accent.Primary, working)
				renderGroup("idle", s.tr("已就绪", "Ready"), theme.Ink3, idle)
				if st.showResolved {
					renderGroup("resolved", s.tr("已完成", "Done"), theme.OkFg, resolved)
				}
			}

			// 4. Merged Scheduled Automations section (compact at bottom of 任务)
			ui.Column().Key("cp-sched-section").Style(
				style.Width(style.Fill), style.Padding(10, 12), style.Radius(12), style.Gap(8),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("⏱ 定时自动任务 · %d", "⏱ Scheduled · %d"), len(schedules))).
						Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
					ui.Spacer()
					s.consoleQuietBtn("cp-sched-new", s.tr("+ 新建定时任务", "+ New Schedule"), func() {
						st.schedNewOpen = true
						if st.schedSpec == "" {
							s.setStr("cp:sched:spec", &st.schedSpec, "09:00")
						}
						s.invalidate()
					})
				})
				for _, sc := range schedules {
					sc := sc
					ui.Row().Key("cp-sc-"+sc.ID).Style(
						style.Padding(8, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
						style.Background(theme.SurfaceLow),
					).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(sc.Title).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
							schedSub := string(sc.Kind)
							if sc.CronExpr != "" {
								schedSub += " · " + sc.CronExpr
							}
							ui.Text(schedSub).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3))
						})
						s.consoleTintedBtn("cp-sc-run-"+sc.ID, s.tr("立即执行", "Run Now"), func() {
							cleanPrompt := strings.TrimSpace(strings.TrimPrefix(sc.Prompt, "[project:"+p.ID+"]"))
							if cleanPrompt == "" {
								cleanPrompt = sc.Title
							}
							item, err := s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
								ProjectID: p.ID,
								Title:     "⏰ " + sc.Title,
								Prompt:    cleanPrompt,
							})
							if err != nil {
								s.viewsSetNotice(s.tr("启动失败：", "Could not start task: ") + err.Error())
								return
							}
							st.openThreadID = item.SessionID
							s.invalidate()
						})
					})
				}
			})

			// 5. Team Shared Snapshots (shown when snapshots exist or share form is open)
			if isTeam {
				cu := &teamProj(s).cu
				if cu.shareSession != "" {
					s.collabShareForm(p)
				}
				if len(collab.snaps) > 0 {
					s.collabSnapshotsCard(p, collab)
				}
			}
		})
	})
}

// renderClaudeProjectThreadDrillDown renders a background task's full transcript
// and reply composer in-place inside the Right Pane.
func (s *Shell) renderClaudeProjectThreadDrillDown(p memory.ProjectMeta, cfg ClaudeProjectConfig, subID string) {
	accent := s.consoleAccent()
	st := cpUI(s)
	rec := s.sessionByID(subID)
	if rec == nil {
		st.openThreadID = ""
		return
	}
	if st.lastSubSess != subID {
		st.lastSubSess = subID
		st.subScroll.ScrollTo(0, math.MaxFloat32)
	}
	th := cfg.Threads[subID]
	msgs := s.sessionMsgsLocked(subID)
	running := s.isSessionRunningLocked(subID)

	ui.Column().Key("cp-sub-drill-"+subID).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Background(theme.Surface), style.Position(style.Relative),
	).Children(func() {
		// Drill-down header
		ui.Row().Key("cp-sub-hdr").Style(
			style.Height(40), style.Padding(0, 12), style.Align(style.Center), style.Gap(8),
			style.Background(theme.SurfaceLow), style.NoShrink(true),
		).Children(func() {
			s.consoleQuietBtn("cp-sub-back", s.tr("← 任务", "← Tasks"), func() {
				st.openThreadID = ""
				s.invalidate()
			})
			ui.Text(targetEmoji(th.Target)+" "+rec.Title).Style(
				style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink),
				style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			)
			if s.isTeamProject(p.ID) && rec.MsgCount > 0 {
				recCopy := *rec
				s.consoleQuietBtn("cp-sub-snap", s.tr("分享快照", "Share Snapshot"), func() {
					st.openThreadID = ""
					s.openShareForm(recCopy, p.ID)
				})
			}
			s.consoleQuietBtn("cp-sub-wb", s.tr("在工作台打开 ↗", "Workbench ↗"), func() {
				s.switchSession(subID)
				s.consoleSwitchView(cViewChat)
			})
			if th.Status != ProjThreadResolved {
				s.consoleTintedBtn("cp-sub-resolve", s.tr("✓ 完成", "✓ Done"), func() {
					_, _ = s.SetProjectThreadStatus(context.Background(), mcpserver.ProjectThreadStatusRequest{
						ProjectID: p.ID,
						SessionID: subID,
						Status:    ProjThreadResolved,
					})
					st.openThreadID = ""
					s.invalidate()
				})
			}
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		if th.RoomTaskRunID != "" && project.TeamProjectID(p.ID) {
			toRoom := s.projectTabSetter(p.ID)
			ui.Row().Key("cp-sub-collab").Style(style.Padding(6, 12), style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
				s.consoleQuietBtn("cp-sub-session", s.tr("返回协作会话", "Shared session"), func() {
					st.cardTabs[p.ID] = "room"
					st.visitedTabs[p.ID] = "room"
					st.rightTab = "room"
					toRoom("room")
					s.openTaskSession(p.ID, th.RoomTaskRunID)
				})
				ui.Text(s.tr("会话成员可查看执行步骤，回复预览需主动开启", "Members see execution steps. Reply previews are opt-in.")).Style(style.FontSize(11), style.TextColor(theme.Ink2))
			})
		}
		if th.Status == ProjThreadWaiting {
			ui.Row().Key("cp-sub-wait-bar").Style(
				style.Padding(8, 12), style.Gap(8), style.Align(style.Center),
				style.Background(theme.WaitBg), style.NoShrink(true),
			).Children(func() {
				reason := th.WaitReason
				if reason == "" {
					reason = s.tr("此任务正在等待你的确认或补充说明", "Waiting for your approval or input")
				}
				ui.Text("● "+reason).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.WaitFg), style.Grow(1))
				if th.QueuedForDevice == "" {
					s.consolePrimaryBtn("cp-sub-approve-now", s.tr("批准继续", "Approve"), func() {
						s.sendToThreadFromUI(p.ID, subID, "approve")
					})
				}
			})
		}

		// Task transcript ScrollView
		sv := ui.ScrollView().Key("cp-sub-sv-"+subID).TrackScroll(st.subScroll).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		)
		var inner ui.Element
		sv.Children(func() {
			inner = ui.Column().Style(style.Width(style.Fill), style.Padding(14, 16, 20, 16), style.Gap(14))
			inner.Children(func() {
				for i, m := range msgs {
					if m == nil || m.role == roleStep {
						continue
					}
					if m.role == roleAgent && m.provisional && m.done {
						continue
					}
					s.renderClaudeProjectMessageItem(fmt.Sprintf("cpsm-%d-%d", m.id, i), m)
				}
				if running {
					ui.Row().Key("cp-sub-running").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						theme.Mark(4.5, true, ui.Current().Now())
						ui.Text(s.tr("任务正在执行…", "Task is running…")).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
				}
			})
		})

		svSz := sv.Size()
		inSz := inner.Size()
		mCnt := len(msgs)
		ui.Effect(func() {
			sh := svSz.Get().Height
			ih := inSz.Get().Height
			if sh > 0 && ih > sh && (mCnt > 0 || running) {
				st.subScroll.ScrollTo(0, math.MaxFloat32)
			}
		})

		// Task in-place Reply composer
		subKey := "cp:sub:in:" + subID
		curSubDraft := st.subDrafts[subID]
		subSig := s.strSig(subKey, &curSubDraft)
		submitSub := func() {
			txt := strings.TrimSpace(subSig.Peek())
			imgs, files := s.pendingAttachments(subID)
			media := promptMedia{imgs: imgs, files: files}
			if txt == "" {
				if media.empty() {
					return
				}
				txt = media.defaultText(s)
			}
			if !s.sendMediaToThreadFromUI(p.ID, subID, txt, media) {
				return
			}
			subSig.Set("")
			st.subDrafts[subID] = ""
			if !media.empty() {
				s.setPendingAttachments(subID, nil, nil)
			}
			st.subScroll.ScrollTo(0, math.MaxFloat32)
			s.invalidate()
		}

		compWrap := ui.Box().Key("cp-sub-comp-wrap")
		compSize := compWrap.Size()
		compWrap.Style(
			style.Width(style.Fill), style.Padding(6, 12, 12, 12), style.NoShrink(true),
		).Children(func() {
			ui.Column().Key("cp-sub-comp").Style(
				style.Padding(8, 10, 8, 12), style.Radius(14), style.Gap(6),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1),
				style.Dynamic(func() style.Attr {
					_ = s.themeSig().Get()
					if st.subFocusSig.Get() {
						return style.BorderColor(accent.Primary)
					}
					return style.BorderColor(theme.Outline)
				}),
			).Children(func() {
				s.sessionPendingStrip("cp-sub", subID)
				keepInput := s.keepCockpitInput(&st.subInput, st.subFocusSig, subID)
				subTA := ui.TextArea(subSig).Lines(1, 4).
					OnPaste(func(text string) bool { return s.TryPasteComposerAttachmentForSession(subID, text) }).
					Placeholder(s.tr("在此任务中补充说明（或输入 approve 批准）…", "Reply in task (e.g. approve / revision notes)…")).
					OnChange(func() {
						st.subDrafts[subID] = subSig.Peek()
					}).
					OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyEnter && k.Mods == 0 {
							subSig.Set(k.Text())
							submitSub()
							k.SetText(subSig.Peek())
							return true
						}
						return false
					})
				subTA.Key("cp-sub-ta-"+subID).Style(
					style.Width(style.Fill), style.MinHeight(28), style.FontSize(12.5),
					style.Background(style.Transparent), style.BorderWidth(0),
				)
				keepInput(subTA)
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					s.sessionUploadButton("cp-sub-upload", 24, subID)
					s.permissionChip(permAtThread, subID, nil)
					ui.Spacer()
					if running {
						s.consoleQuietBtn("cp-sub-abort", s.tr("停止", "Stop"), func() {
							_, _ = s.StopChatSession(context.Background(), subID)
						})
					}
					s.consolePrimaryBtn("cp-sub-send", s.tr("发送", "Send"), submitSub)
				})
			})
		})
		if s.permPopOpen(permAtThread) {
			s.cockpitPopScrim("cp-sub-scrim")
			s.permissionPopover(permAtThread, subID, cockpitPopAbove(compSize))
		}
	})
}

// ==================== SCHEDULE HELPERS ====================

func (s *Shell) projectSchedulesFor(projectID string) []apps.ScheduledTask {
	if s == nil || s.data == nil || s.data.Schedules == nil {
		return nil
	}
	prefix := "[project:" + projectID + "]"
	var out []apps.ScheduledTask
	for _, sc := range s.data.Schedules.List(true) {
		if sc.ProjectID == projectID || sc.TargetSession == "proj-coord-"+projectID || slices.Contains(sc.MountedProjects, projectID) || strings.Contains(sc.Prompt, prefix) {
			out = append(out, sc)
		}
	}
	return out
}

func toCronExpr(spec string) string {
	spec = strings.TrimSpace(spec)
	if len(strings.Fields(spec)) == 5 {
		return spec
	}
	if parts := strings.Split(spec, ":"); len(parts) == 2 {
		h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		m, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 == nil && err2 == nil && h >= 0 && h <= 23 && m >= 0 && m <= 59 {
			return fmt.Sprintf("%d %d * * *", m, h)
		}
	}
	return "0 9 * * *"
}

// ==================== 4-SECTION PROJECT SETTINGS MODAL ====================

func (s *Shell) renderClaudeProjectSettingsModal(p memory.ProjectMeta, cfg ClaudeProjectConfig, leaveArchivedOrDeleted func()) {
	st := cpUI(s)
	closeModal := func() {
		st.settingsOpen = false
		st.deleteArmed = false
		s.invalidate()
	}

	ui.Box().Key("cp-set-scrim").Style(
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
		style.Background(style.RGBA(18, 20, 26, 0.42)), style.ZIndex(60),
		style.Align(style.Center), style.Justify(style.Center),
	).OnClick(closeModal).Children(func() {
		ui.Row().Key("cp-set-dialog").Style(
			style.Width(760), style.Height(550), style.Radius(20),
			style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Overflow(style.Clip),
		).OnClick(func() {}).Children(func() {
			// Left Sidebar inside Project Settings
			ui.Column().Key("cp-set-nav").Style(
				style.Width(184), style.Height(style.Fill), style.Padding(16, 12), style.Gap(4),
				style.Background(theme.SurfaceLow), style.NoShrink(true),
			).Children(func() {
				ui.Text(s.tr("项目设置", "Project Settings")).Style(
					style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink), style.Padding(2, 8, 10, 8),
				)
				navItem := func(id, label string) {
					on := st.settingsTab == id
					bg, fg := style.Transparent, theme.Ink2
					fw := style.Weight(500)
					if on {
						bg, fg = theme.SecContainer, theme.OnSecContainer
						fw = 600
					}
					ui.Row().Key("cp-snav-"+id).Style(
						style.Height(34), style.Padding(0, 10), style.Radius(10), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(label).Children(func() {
						ui.Text(label).Style(style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg))
					}).OnClick(func() {
						st.settingsTab = id
						st.setFeedback = ""
						st.setFeedbackErr = false
						st.deleteArmed = false
						s.invalidate()
					})
				}
				navItem("general", s.tr("基本与要求", "General & Instructions"))
				navItem("memory", s.tr("AI 记住的事", "Memory"))
				navItem("notifications", s.tr("通知与渠道", "Notifications & IM"))
				navItem("environment", s.tr("运行环境", "Environment"))
			})

			ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(theme.Line), style.NoShrink(true))

			// Right Content Area
			ui.Column().Key("cp-set-body").Style(
				style.Grow(1), style.MinWidth(0), style.Height(style.Fill),
			).Children(func() {
				ui.Row().Style(style.Height(46), style.Padding(0, 18), style.Align(style.Center)).Children(func() {
					ui.Text(p.Title).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					if st.setFeedback != "" {
						fbFg := theme.OkFg
						if st.setFeedbackErr {
							fbFg = theme.ErrFg
						}
						ui.Text(st.setFeedback).Style(style.FontSize(11.5), style.TextColor(fbFg), style.Padding(0, 10, 0, 0))
					}
					s.consoleQuietBtn("cp-set-close", s.tr("关闭", "Close"), closeModal)
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

				sv := ui.ScrollView().Key("cp-set-sv-"+st.settingsTab).TrackScroll(s.consoleScrollState("cp-set:"+p.ID+":"+st.settingsTab)).Style(
					style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
				)
				sv.Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.Padding(16, 20, 28, 20), style.Gap(16)).Children(func() {
						switch st.settingsTab {
						case "memory":
							s.renderProjSettingsMemory(p, cfg, st)
						case "notifications":
							s.renderProjSettingsNotifications(p, cfg, st)
						case "environment":
							s.renderProjSettingsEnvironment(p, cfg, st)
						default:
							s.renderProjSettingsGeneral(p, cfg, st, leaveArchivedOrDeleted)
						}
					})
				})
			})
		})
	})
}

func (s *Shell) renderProjSettingsGeneral(p memory.ProjectMeta, cfg ClaudeProjectConfig, st *claudeProjUIState, leaveArchivedOrDeleted func()) {
	// 1. Single source of truth for Project Instructions (AGENTS.md)
	ui.Column().Style(style.Gap(6)).Children(func() {
		ui.Text(s.tr("给 AI 的要求", "Instructions for AI")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(s.tr("项目助手与每个后台任务都会遵循这些要求（保存在项目 AGENTS.md）。", "Rules and preferences followed across this project (AGENTS.md).")).
			Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		s.bindArea("cp:set:instr", &st.setInstrDraft, nil).Lines(5, 8).
			Placeholder(s.tr("例如：代码先写测试；对外发布或推送仓库前必须等我确认…", "e.g. Never publish or push without my explicit confirmation…")).
			Key("cp-set-instr-ta").Style(
			style.Width(style.Fill), style.Padding(8, 10), style.Radius(10),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Font(mono), style.FontSize(12),
		)
		ui.Row().Style(style.Justify(style.End)).Children(func() {
			s.consolePrimaryBtn("cp-set-save-instr", s.tr("保存要求", "Save Instructions"), func() {
				draft := s.strSig("cp:set:instr", &st.setInstrDraft).Peek()
				if s.mem == nil {
					return
				}
				_, err := s.mem.SetProjectRules(p.ID, draft)
				if note, proposed := s.proposedNotice(err); proposed {
					s.collabStale(p.ID)
					st.setFeedback = note
					st.setFeedbackErr = false
					s.invalidate()
					return
				}
				if err != nil {
					st.setFeedback = s.teamErrText(err)
					st.setFeedbackErr = true
					s.invalidate()
					return
				}
				s.setStr("cp:ctx:instr", &st.ctxInstrDraft, draft)
				s.sess.scopeSent = false
				st.setFeedback = s.tr("已保存", "Saved")
				st.setFeedbackErr = false
				s.invalidate()
			})
		})
	})

	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

	// 2. Model Configuration: Project Assistant vs Background Tasks
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Text(s.tr("模型选择", "Models")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))

		coordM := cfg.CoordinatorModel
		if coordM == "" {
			coordM = "deepseek-v4-flash"
		}
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("项目助手模型：", "Assistant:")).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Width(130))
			for _, m := range wbModelCatalog {
				m := m
				if coordM == m {
					s.consoleTintedBtn("cp-cm-"+m, m, func() {})
				} else {
					s.consoleQuietBtn("cp-cm-"+m, m, func() {
						_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
							c.CoordinatorModel = m
							c.CoordinatorThinking = wbClampThinkingForModel(m, c.CoordinatorThinking)
						})
						s.EnsureProjectCoordinatorSession(p.ID)
						st.setFeedback = s.tr("已更新项目助手模型", "Updated assistant model")
						st.setFeedbackErr = false
						s.invalidate()
					})
				}
			}
		})

		threadM := cfg.ThreadModel
		if threadM == "" {
			threadM = "deepseek-v4-flash"
		}
		threadT := wbClampThinkingForModel(threadM, cfg.ThreadThinking)
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("后台任务模型：", "Background tasks:")).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Width(130))
			for _, m := range wbModelCatalog {
				m := m
				if threadM == m {
					s.consoleTintedBtn("cp-tm-"+m, m, func() {})
				} else {
					s.consoleQuietBtn("cp-tm-"+m, m, func() {
						_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
							c.ThreadModel = m
							c.ThreadThinking = wbClampThinkingForModel(m, c.ThreadThinking)
						})
						st.setFeedback = s.tr("已更新后台任务模型", "Updated task model")
						st.setFeedbackErr = false
						s.invalidate()
					})
				}
			}
		})

		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("任务思考深度：", "Task effort:")).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Width(130))
			for _, lv := range wbSupportedThinkingLevels(threadM) {
				lv := lv
				if threadT == lv {
					s.consoleTintedBtn("cp-tt-"+lv, lv, func() {})
				} else {
					s.consoleQuietBtn("cp-tt-"+lv, lv, func() {
						_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
							c.ThreadModel = threadM
							c.ThreadThinking = lv
						})
						st.setFeedback = s.tr("已更新思考深度", "Updated effort")
						st.setFeedbackErr = false
						s.invalidate()
					})
				}
			}
		})
	})

	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

	// 3. Archive & Two-Step Permanent Delete
	ui.Column().Style(style.Gap(8)).Children(func() {
		ui.Text(s.tr("归档与删除", "Archive & Delete")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(s.tr("归档会把项目移出列表但保留磁盘文件；永久删除会彻底移除项目文件与记录。", "Archive hides the project while keeping files on disk; Permanent Delete removes all project files and records.")).
			Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			s.consoleQuietBtn("cp-set-archive", s.tr("归档项目", "Archive Project"), func() {
				if s.mem == nil {
					return
				}
				if err := s.mem.ArchiveProjectSpace(p.ID); err != nil {
					st.setFeedback = s.teamErrText(err)
					st.setFeedbackErr = true
					s.invalidate()
					return
				}
				s.UnmountProjectFromAllSessions(p.ID)
				leaveArchivedOrDeleted()
				s.viewsSetNotice(s.tr("已归档项目：", "Archived project: ") + p.Title)
			})

			if !st.deleteArmed {
				s.consoleQuietBtn("cp-set-del-arm", s.tr("永久删除项目", "Delete Permanently"), func() {
					st.deleteArmed = true
					s.invalidate()
				})
			} else {
				ui.Row().Key("pd-del-ok").Style(
					style.Height(30), style.Padding(0, 14), style.Radius(999), style.Align(style.Center),
					style.Background(theme.ErrBg), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("确认永久删除", "Confirm Delete")).Children(func() {
					ui.Text(s.tr("确认永久删除", "Confirm Delete")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.ErrFg), style.SingleLine(true))
				}).OnClick(func() {
					if s.mem == nil {
						return
					}
					if _, err := s.mem.PurgeProject(p.ID, s.sessDB); err != nil {
						st.setFeedback = s.teamErrText(err)
						st.setFeedbackErr = true
						s.invalidate()
						return
					}
					ve := viewsExt(s)
					s.UnmountProjectFromAllSessions(p.ID)
					_ = s.bizDeleteProject(p.ID)
					delete(ve.projectScopes, p.ID)
					delete(ve.projectDomainOverride, p.ID)
					delete(ve.projectMembers, p.ID)
					leaveArchivedOrDeleted()
					s.viewsSetNotice(s.tr("已永久删除项目：", "Deleted project: ") + p.Title)
				})
				s.consoleQuietBtn("cp-set-del-cancel", s.tr("取消", "Cancel"), func() {
					st.deleteArmed = false
					s.invalidate()
				})
			}
		})
	})
}

func (s *Shell) renderProjSettingsNotifications(p memory.ProjectMeta, cfg ClaudeProjectConfig, st *claudeProjUIState) {
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Text(s.tr("任务完成提醒", "Task Notifications")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
				ui.Text(s.tr("后台任务完成后自动向项目助手汇报", "Summarize finished tasks in Project Assistant")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink))
				ui.Text(s.tr("任务完成或需要你决定时，自动在左侧对话汇总进展。", "Automatically report progress when background tasks finish or need your input.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})
			lbl := s.tr("已开启", "On")
			if !cfg.CoordinatorEnabled {
				lbl = s.tr("已关闭", "Off")
			}
			s.consoleTintedBtn("cp-set-coord-tog", lbl, func() {
				_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
					c.CoordinatorEnabled = !c.CoordinatorEnabled
				})
				s.invalidate()
			})
		})

		ui.Text(s.tr("外部通知时机：", "Notify me:")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
		ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
			for _, opt := range []struct{ id, lbl string }{
				{ProjNotifyNeedsYou, s.tr("仅在需要我决定时（推荐）", "Only when needed")},
				{ProjNotifyEveryReply, s.tr("每次任务更新", "Every update")},
				{ProjNotifyNever, s.tr("静默不打扰", "Never")},
			} {
				opt := opt
				if cfg.NotifyPolicy == opt.id {
					s.consoleTintedBtn("cp-np-"+opt.id, opt.lbl, func() {})
				} else {
					s.consoleQuietBtn("cp-np-"+opt.id, opt.lbl, func() {
						_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
							c.NotifyPolicy = opt.id
						})
						s.invalidate()
					})
				}
			}
		})
	})

	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

	// Mobile IM Channel Bridge Binding (Feishu & Telegram)
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Text(s.tr("手机飞书 / Telegram 直连", "Mobile Feishu / Telegram Bridge")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(s.tr("绑定后，用手机飞书或 Telegram 发消息会直接进入此项目的项目助手，并支持远程查看与批准待办任务。", "Route Feishu / Telegram messages directly to this project's assistant and approve tasks from your phone.")).
			Style(style.FontSize(11.5), style.LineHeight(1.5), style.TextColor(theme.Ink3))

		feishuWild := slices.Contains(cfg.BoundChannels, "feishu:*")
		tgWild := slices.Contains(cfg.BoundChannels, "telegram:*")
		ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
			fLbl := s.tr("绑定为飞书默认项目", "Bind Feishu Default")
			if feishuWild {
				fLbl = s.tr("✓ 已绑定飞书默认项目", "✓ Feishu Bound")
			}
			s.consoleTintedBtn("cp-bind-feishu", fLbl, func() {
				s.BindChannelToClaudeProject("feishu:*", p.ID, !feishuWild)
				st.setFeedback = s.tr("已更新飞书渠道绑定", "Updated Feishu binding")
				st.setFeedbackErr = false
				s.invalidate()
			})

			tLbl := s.tr("绑定为 Telegram 默认项目", "Bind Telegram Default")
			if tgWild {
				tLbl = s.tr("✓ 已绑定 Telegram 默认项目", "✓ Telegram Bound")
			}
			s.consoleTintedBtn("cp-bind-tg", tLbl, func() {
				s.BindChannelToClaudeProject("telegram:*", p.ID, !tgWild)
				st.setFeedback = s.tr("已更新 Telegram 渠道绑定", "Updated Telegram binding")
				st.setFeedbackErr = false
				s.invalidate()
			})
		})
		if len(cfg.BoundChannels) > 0 {
			ui.Text(s.tr("当前已绑定会话：", "Bound channels: ")+strings.Join(cfg.BoundChannels, ", ")).
				Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
		}
	})
}

func (s *Shell) renderProjSettingsMemory(p memory.ProjectMeta, cfg ClaudeProjectConfig, st *claudeProjUIState) {
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
				ui.Text(s.tr("自动记住项目经验", "Auto-Memory")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("开启后，AI 会在推进过程中自动把重要经验记录下来，并在对话中轻提示「📝 已记住：…」。", "When on, AI records durable project lessons in MEMORY.md and shows a quiet notice in chat.")).
					Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})
			togLbl := s.tr("自动记忆：开", "Auto: On")
			if !cfg.AutoMemory {
				togLbl = s.tr("自动记忆：关", "Auto: Off")
			}
			s.consoleTintedBtn("cp-ctx-mem-tog", togLbl, func() {
				_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
					c.AutoMemory = !c.AutoMemory
				})
				s.invalidate()
			})
		})

		addQuickMem := func() {
			note := strings.TrimSpace(s.strSig("cp:ctx:memquick", &st.ctxMemQuick).Peek())
			if note == "" {
				return
			}
			_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) { c.AutoMemory = true })
			added := func(err error) {
				if err != nil {
					st.setFeedback = s.teamErrText(err)
					st.setFeedbackErr = true
					s.invalidate()
					return
				}
				s.setStr("cp:ctx:memquick", &st.ctxMemQuick, "")
				s.setStr("cp:ctx:mem", &st.ctxMemDraft, s.ReadProjectAutoMemory(p.ID))
				if coord := s.EnsureProjectCoordinatorSession(p.ID); coord != nil {
					s.appendCoordinatorSystemNote(coord.ID, s.tr("📝 已记住：", "📝 Remembered: ")+oneLine(note, 96))
				}
				st.setFeedback = s.tr("已添加记忆", "Added memory")
				st.setFeedbackErr = false
				s.invalidate()
			}
			if project.TeamProjectID(p.ID) {
				s.collabRun("memory-add", func(ctx context.Context) error {
					return s.appendTeamMemory(ctx, p.ID, "", note)
				}, added)
				return
			}
			added(s.AppendProjectAutoMemory(p.ID, note))
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			s.bindInput("cp:ctx:memquick", &st.ctxMemQuick, nil).
				Placeholder(s.tr("补充一条让 AI 记住的事（如：每周二发版、禁止直接推送 main）…", "Add something for AI to remember…")).
				OnSubmit(addQuickMem).Key("cp-ctx-memquick-in").Style(style.Grow(1), s.consoleInputStyle())
			s.consoleTintedBtn("cp-ctx-memquick-add", s.tr("添加", "Add"), addQuickMem)
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		ui.Text(s.tr("项目长期目标", "Project Goal")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		s.bindArea("cp:set:goal", &st.setGoalDraft, nil).Lines(2, 4).
			Placeholder(s.tr("这个项目希望达成的长期目标…", "What this project aims to achieve…")).
			Key("cp-set-goal-ta").Style(
			style.Width(style.Fill), style.Padding(8, 10), style.Radius(10),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.FontSize(12.5),
		)

		ui.Text(s.tr("AI 记住的内容（MEMORY.md）", "Saved Memory (MEMORY.md)")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Padding(4, 0, 0, 0))
		s.bindArea("cp:ctx:mem", &st.ctxMemDraft, nil).Lines(6, 11).
			Placeholder(s.tr("所有任务共享读取的经验与事实…", "Shared project memory notes…")).
			Key("cp-set-mem-ta").Style(
			style.Width(style.Fill), style.Padding(8, 10), style.Radius(10),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Font(mono), style.FontSize(12),
		)
		ui.Row().Style(style.Justify(style.End)).Children(func() {
			s.consolePrimaryBtn("cp-set-save-mem", s.tr("保存目标与记忆", "Save"), func() {
				goal := s.strSig("cp:set:goal", &st.setGoalDraft).Peek()
				memBody := s.strSig("cp:ctx:mem", &st.ctxMemDraft).Peek()
				_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
					c.InitialGoal = strings.TrimSpace(goal)
				})
				st.setFeedback = s.tr("已保存", "Saved")
				st.setFeedbackErr = false
				if strings.TrimSpace(memBody) != s.ReadProjectAutoMemory(p.ID) {
					if err := s.WriteProjectAutoMemory(p.ID, memBody); err != nil {
						st.setFeedback = s.tr("保存失败：", "Could not save: ") + err.Error()
						st.setFeedbackErr = true
					} else if project.TeamProjectID(p.ID) {
						s.SyncTeamProjects()
					}
				}
				s.invalidate()
			})
		})
	})
}

func (s *Shell) renderProjSettingsEnvironment(p memory.ProjectMeta, cfg ClaudeProjectConfig, st *claudeProjUIState) {
	team := s.isPrimaryServerTeamProject(p.ID)
	// 1. Cloud & Default Task Target
	ui.Column().Style(style.Gap(8)).Children(func() {
		ui.Text(s.tr("默认执行环境", "Execution Environment")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		if team {
			ui.Text(s.tr("团队项目支持云端沙箱与本机混合执行任务；下方「你的电脑」受信目录与环境变量仅保存在你当前设备，不会同步给其他成员。", "Team projects support hybrid cloud sandbox + local Mac tasks; your local folders and .env secrets below stay strictly on this device.")).
				Key("cp-env-team-note").Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink2))
		}
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("默认任务运行位置：", "Default run location:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
			targets, picked := s.newThreadTargets(p.ID, cfg.DefaultTarget)
			for _, opt := range targets {
				opt := opt
				if picked == opt.id {
					s.consoleTintedBtn("cp-env-dt-"+opt.id, opt.lbl, func() {})
				} else {
					s.consoleQuietBtn("cp-env-dt-"+opt.id, opt.lbl, func() {
						_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
							c.DefaultTarget = opt.id
						})
						s.invalidate()
					})
				}
			}
		})

		ui.Text(s.tr("关联代码仓库", "Linked Repositories")).
			Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Padding(4, 0, 0, 0))
		for idx, rp := range cfg.Environment.Repos {
			idx, rp := idx, rp
			lbl := rp.URL
			if lbl == "" {
				lbl = rp.LocalPath
			}
			if rp.Branch != "" {
				lbl += " (" + rp.Branch + ")"
			}
			ui.Row().Key(fmt.Sprintf("cp-rp-%d", idx)).Style(
				style.Padding(6, 10), style.Radius(8), style.Background(theme.SurfaceLow), style.Align(style.Center),
			).Children(func() {
				ui.Text(lbl).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
				s.consoleQuietBtn(fmt.Sprintf("cp-rp-del-%d", idx), "×", func() {
					_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
						if idx < len(c.Environment.Repos) {
							c.Environment.Repos = slices.Delete(c.Environment.Repos, idx, idx+1)
						}
					})
					s.invalidate()
				})
			})
		}
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			s.bindInput("cp:set:repourl", &st.setRepoURL, nil).
				Placeholder(s.tr("Git 仓库 URL 或 owner/repo", "Git URL or owner/repo")).
				Key("cp-set-repourl").Style(style.Grow(1), s.consoleInputStyle())
			s.bindInput("cp:set:repolocal", &st.setRepoLocal, nil).
				Placeholder(s.tr("本地检出路径（可选）", "Local checkout path (optional)")).
				Key("cp-set-repolocal").Style(style.Grow(1), s.consoleInputStyle())
			s.consoleTintedBtn("cp-set-repoadd", s.tr("+ 添加", "+ Add"), func() {
				u := strings.TrimSpace(s.strSig("cp:set:repourl", &st.setRepoURL).Peek())
				lp := strings.TrimSpace(s.strSig("cp:set:repolocal", &st.setRepoLocal).Peek())
				if u == "" && lp == "" {
					return
				}
				if lp != "" {
					lp = expandHomeTilde(lp)
				}
				_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
					c.Environment.Repos = append(c.Environment.Repos, ClaudeProjectRepo{URL: u, LocalPath: lp})
				})
				s.setStr("cp:set:repourl", &st.setRepoURL, "")
				s.setStr("cp:set:repolocal", &st.setRepoLocal, "")
				s.invalidate()
			})
		})

		ui.Text(s.tr("环境变量与密钥（.env，仅存本机不进 Git）", "Environment Variables (.env, local only)")).
			Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Padding(6, 0, 0, 0))
		s.bindArea("cp:set:dotenv", &st.setDotEnvDraft, nil).Lines(3, 6).
			Placeholder("API_KEY=sk-...\nNODE_ENV=production").
			Key("cp-set-dotenv").Style(
			style.Width(style.Fill), style.Padding(8, 10), style.Radius(10),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Font(mono), style.FontSize(11.5),
		)
		ui.Row().Style(style.Justify(style.End)).Children(func() {
			s.consolePrimaryBtn("cp-set-save-dotenv", s.tr("保存环境变量", "Save Env Vars"), func() {
				raw := s.strSig("cp:set:dotenv", &st.setDotEnvDraft).Peek()
				if err := s.SetProjectEnvVarsFromDotEnv(p.ID, raw); err != nil {
					st.setFeedback = err.Error()
					st.setFeedbackErr = true
				} else {
					st.setFeedback = s.tr("已保存环境变量", "Saved env vars")
					st.setFeedbackErr = false
				}
				s.invalidate()
			})
		})
	})

	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

	// 2. Your Computer & Trusted Local Folders
	ui.Column().Style(style.Gap(8)).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
				ui.Text(s.tr("你的电脑", "Your Computer")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("暂停时本机任务会安全排队，恢复开启后自动继续执行。", "When paused, local tasks queue safely and resume when turned back on.")).
					Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})
			cLbl := s.tr("已开启", "On")
			if !cfg.Environment.LocalComputerEnabled {
				cLbl = s.tr("已暂停", "Paused")
			}
			s.consoleTintedBtn("cp-set-local-tog", cLbl, func() {
				var enabledNow bool
				_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
					c.Environment.LocalComputerEnabled = !c.Environment.LocalComputerEnabled
					enabledNow = c.Environment.LocalComputerEnabled
				})
				if enabledNow {
					resumed := s.ResumeQueuedLocalProjectThreads(p.ID)
					if resumed > 0 {
						st.setFeedback = fmt.Sprintf(s.tr("已唤醒 %d 个排队的本机任务", "Resumed %d queued local tasks"), resumed)
						st.setFeedbackErr = false
					}
				}
				s.invalidate()
			})
		})

		ui.Text(s.tr("免询问受信本地目录", "Trusted Local Folders")).
			Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
		for idx, dir := range cfg.Environment.TrustedFolders {
			idx, dir := idx, dir
			ui.Row().Key(fmt.Sprintf("cp-tf-%d", idx)).Style(
				style.Padding(6, 10), style.Radius(8), style.Background(theme.SurfaceLow), style.Align(style.Center),
			).Children(func() {
				ui.Text(dir).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
				s.consoleQuietBtn(fmt.Sprintf("cp-tf-del-%d", idx), "×", func() {
					_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
						if idx < len(c.Environment.TrustedFolders) {
							c.Environment.TrustedFolders = slices.Delete(c.Environment.TrustedFolders, idx, idx+1)
						}
					})
					s.invalidate()
				})
			})
		}
		addTrusted := func() {
			raw := strings.TrimSpace(s.strSig("cp:set:trustdir", &st.setTrustedDir).Peek())
			if raw == "" {
				return
			}
			exp := filepath.Clean(expandHomeTilde(raw))
			_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
				if !slices.Contains(c.Environment.TrustedFolders, exp) {
					c.Environment.TrustedFolders = append(c.Environment.TrustedFolders, exp)
				}
			})
			s.setStr("cp:set:trustdir", &st.setTrustedDir, "")
			s.invalidate()
		}
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			s.bindInput("cp:set:trustdir", &st.setTrustedDir, nil).
				Placeholder(s.tr("输入本地文件夹路径（如 ~/Downloads）…", "Local folder path (e.g. ~/Downloads)…")).
				OnSubmit(addTrusted).Key("cp-set-trustdir").Style(style.Grow(1), s.consoleInputStyle())
			s.consoleTintedBtn("cp-set-trustadd", s.tr("+ 添加目录", "+ Add Folder"), addTrusted)
		})
	})
}
