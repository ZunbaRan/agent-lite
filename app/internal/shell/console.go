package shell

import (
	"fmt"
	_ "image/jpeg"
	_ "image/png"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/a2a"
	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/artifact"
	"agentlite/internal/botroster"
	"agentlite/internal/control"
	"agentlite/internal/macos"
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
	consoleRightW   = 360
	consoleLeftMin  = 188
	consoleLeftMax  = 360
	consoleRightMin = 235
	consoleRightMax = 960
	centerMin       = 360
	consoleSplitGap = 6 // Keep the entire native grip outside adjacent WebViews.
	consoleInset    = 10
)

const (
	cViewOverview      = "overview"
	cViewChat          = "chat"
	cViewAttention     = "attention"
	cViewFeed          = "feed"
	cViewProjects      = "projects"
	cViewProjectDetail = "project-detail"
	cViewFiles         = "files"
	cViewInbox         = "inbox"
	cViewIdeas         = "ideas"
	cViewTasks         = "tasks"
	cViewCalendar      = "calendar"
	cViewSkills        = "skills"
	cViewResources     = "resources"
	cViewAutomations   = "automations"
	cViewHooks         = "hooks"
	cViewSettings      = "settings"
	cViewBuiltinApp    = "builtin-app"
	cViewExtensions    = "extensions"
	cViewModulePage    = "module-page"
)

type consoleState struct {
	leftWidth, rightWidth *ui.Signal[float32]
	cancelWidthSave       func()
	win                   *mygo.Window
	open                  bool

	view             string
	subrailOpen      bool
	subrailQuery     string
	wbExpanded       bool
	wbFolded         map[string]bool // folder groups the user collapsed, by group key
	wbFoldSeen       string          // the active session its group was last unfolded for
	addMenuOpen      bool
	hubMenuOpen      bool
	maximized        bool
	normalBounds     rect
	lastModeSwitchAt time.Time
	inputDraft       string
	drafts           map[string]string // per-session isolated composer drafts
	draftSessID      string            // session ID currently loaded in console:input signal
	searchInput      string
	renamingSessID   string
	renameDraft      string
	deleteConfirmKey string

	// Projects & developer-owned business slot state
	projectFilter      string // "all" | "shared" | "personal"
	activeProjectID    string
	activeBuiltinAppID string // built-in utility app currently docked inside Board (cViewBuiltinApp)
	boardAppFrags      map[string]*fragment
	projectDetailTab   string // "business" | "files" | "rules"
	newProjOpen        bool
	newProjName        string
	newProjKind        string // "product-dev" | "client-delivery" | "growth-campaign" | "general"
	newProjDesc        string

	// Universal File Space state (strictly separated from Artifacts/资源库)
	fileSpaceScope   string // "team" | "personal"
	fileSpaceFolder  string // "all" | "base-common" | "bm-*"
	selectedFilePath string
	filePreviewBody  string

	// Quick-add todo draft in Inbox/待办
	newTodoDraft string

	// Mode 3: T3-style Workbench UI state
	lastChatW       float32
	wbDetailsOpen   bool
	wbTermOpen      bool
	wbRightOpen     bool
	wbRightTab      string // "launcher" | "diff" | "files" | "preview" | "skills"
	wbWorklogFolded map[int]bool
	wbStepOpen      map[string]bool
	wbPreviewFile   string
	markdownPreview *artifactDocState // scoped to synchronous viewer construction
	wbDiffCache     []wbDiffFile
	wbDiffLoadedAt  time.Time

	// Bucket A: Topbar Feed, X-Ray, Toast, New Workbench modal
	feedOpen     bool
	feedMode     string // "rich" | "brief"
	xrayMode     bool
	toastMsg     string
	toastSig     *ui.Signal[string]
	toastUntil   time.Time
	toastGen     uint64
	newWBOpen    bool
	newWBName    string
	newWBWorkDir string
	newWBRunner  string // "local" | "cloud"
	newWBErr     string

	// Agent Lite Module Harness active page state
	activeModuleID     string
	activeModulePageID string

	// Bucket A: IM Chat Right Drawer
	rightDrawerOpen       bool
	rightDrawerTab        string // "cites" | "files" | "team"
	focusedCiteIdx        int
	rdFilesCacheSessID    string
	rdFilesCacheAt        time.Time
	rdFilesCacheVersioned []artifact.Artifact
	rdFilesCacheCards     []apps.CardArtifact
	rdFilesCacheFiles     []apps.FileArtifact

	// Parent-Child Side Task Split Pane (side_task.go)
	sideTaskPaneOpen bool
	activeSideTaskID string
	sideTaskDraft    string

	// Bucket A: IM Chat composer attach/mention, reply quote & 2-step Review Modal
	attachMenuOpen  bool
	imCompFocused   bool
	wbCompFocused   bool
	imFocusSig      *ui.Signal[bool]
	wbFocusSig      *ui.Signal[bool]
	imTA            *ui.TextAreaElement
	imTASess        string
	imTAGen         uint64
	replyQuoteText  string
	replyQuoteFrom  string
	replyQuoteMsgID int
	reviewConfirmID int
}

func (s *Shell) ensureConsoleWidths() {
	if s.console.leftWidth != nil {
		return
	}
	prefs := s.settings.get()
	left, right := prefs.ConsoleLeftWidth, prefs.ConsoleRightWidth
	if left == 0 {
		left = consoleSubrailW
	}
	if right == 0 {
		right = consoleRightW
	}
	s.console.leftWidth = ui.NewSignal(min(max(left, consoleLeftMin), consoleLeftMax))
	s.console.rightWidth = ui.NewSignal(min(max(right, consoleRightMin), consoleRightMax))
}

// Only user edits fire OnChange. Layout clamping never overwrites a preference.
func (s *Shell) scheduleWidthSave() {
	if cancel := s.console.cancelWidthSave; cancel != nil {
		cancel()
	}
	s.console.cancelWidthSave = ui.Current().After(350*time.Millisecond, func() {
		s.console.cancelWidthSave = nil
		left, right := s.console.leftWidth.Peek(), s.console.rightWidth.Peek()
		s.settings.update(func(p *Settings) {
			p.ConsoleLeftWidth, p.ConsoleRightWidth = left, right
		})
	})
}

func (s *Shell) hasActivePreviewSurface() bool {
	if s.artifactUI != nil && s.artifactUI.board != nil && s.artifactUI.board.doc.session == s.activeSessID() {
		return true
	}
	if _, _, ok := s.activeBuilderAppForWorkbench(); ok {
		return true
	}
	if _, _, ok := s.activeStrictOfficeForWorkbench(); ok {
		return true
	}
	if _, _, ok := s.activeStudioArtifactForWorkbench(); ok {
		return true
	}
	return false
}

func (s *Shell) consoleRightVisible(wb bool) bool {
	if wb {
		return s.console.sideTaskPaneOpen || s.console.wbRightOpen
	}
	return s.console.rightDrawerOpen || s.console.sideTaskPaneOpen ||
		s.console.wbRightOpen && s.console.wbRightTab == "preview" && s.hasActivePreviewSurface()
}

func (s *Shell) consoleRightPanel(wb bool) {
	switch {
	case wb && s.console.sideTaskPaneOpen:
		s.consoleSideTaskPane()
	case wb:
		s.consoleWbRightPanel()
	case s.console.rightDrawerOpen || s.console.sideTaskPaneOpen:
		s.consoleRightDrawer()
	default:
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLow)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Padding(6, 10), style.Gap(6), style.Align(style.Center)).Children(func() {
				if modID, pageID := s.activePreviewFullModuleTarget(); modID != "" {
					mini("av-full-mod", s.tr("全屏打开 ↗", "Full Screen ↗")).OnClick(func() {
						s.focusActivePreviewBeforeFullScreen(modID)
						s.pushConsoleNavFrame(s.currentConsoleNavFrame())
						iaExt(s).navRestoring = true
						s.openModuleBoardPage(modID, pageID)
						iaExt(s).navRestoring = false
					})
				}
				ui.Spacer()
				mini("av-close", s.tr("关闭预览", "Close preview")).OnClick(func() { s.console.wbRightOpen = false; s.invalidate() })
			})
			s.consoleWbPreviewSurface()
		})
	}
}

func (s *Shell) focusActivePreviewBeforeFullScreen(modID string) {
	switch modID {
	case artifactBuilderModuleID:
		if res, _, ok := s.activeBuilderAppForWorkbench(); ok && res.ArtifactID != "" {
			st := s.builderState()
			st.mu.Lock()
			st.boardAppID = res.ArtifactID
			st.boardDetailOpen = true
			st.boardGalleryForced = false
			st.mu.Unlock()
		}
	case artifactStudioModuleID:
		if res, _, ok := s.activeStudioArtifactForWorkbench(); ok && res.Root != "" {
			st := s.studioState()
			st.mu.Lock()
			st.boardRoot = res.Root
			st.boardDetailOpen = true
			st.boardGalleryForced = false
			st.mu.Unlock()
		}
	}
}

func (s *Shell) activePreviewFullModuleTarget() (moduleID, pageID string) {
	if _, _, ok := s.activeBuilderAppForWorkbench(); ok {
		return artifactBuilderModuleID, artifactBuilderPageID
	}
	if _, _, ok := s.activeStrictOfficeForWorkbench(); ok {
		return strictOfficeModuleID, strictOfficePageID
	}
	if _, _, ok := s.activeStudioArtifactForWorkbench(); ok {
		return artifactStudioModuleID, artifactStudioPageID
	}
	return "", ""
}

func (s *Shell) consoleRightSplit(center, right func()) {
	ui.Split(s.console.rightWidth, center, func() {
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.BorderWidth(0, 0, 0, 1), style.BorderColor(func() style.Color {
			_ = s.themeSig().Get()
			return theme.Line
		})).Children(right)
	}).Second().Gap(consoleSplitGap).Reset(consoleRightW).
		Limits(ui.SplitLimits{FirstMin: centerMin, SecondMin: consoleRightMin, SecondMax: consoleRightMax}).
		Key("console-right-split").Role(ui.RoleGroup).Label(s.tr("调整右侧面板宽度", "Resize right panel")).
		Style(style.Width(style.Fill), style.Height(style.Fill)).OnChange(s.scheduleWidthSave)
}

// Detached Chat modules share Console's preferred right width.
func (s *Shell) detachedConversation(wb bool, center func()) {
	s.ensureConsoleWidths()
	if s.consoleRightVisible(wb) && ui.Current().Size().Peek().Width >= centerMin+consoleRightMin+consoleSplitGap {
		s.consoleRightSplit(center, func() { s.consoleRightPanel(wb) })
	} else {
		center()
	}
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
	if s.console.drafts == nil {
		s.console.drafts = map[string]string{}
	}
}

func (s *Shell) consoleDraftSessionID() string {
	return s.DraftSessionID()
}

func (s *Shell) stashConsoleDraft(sessID, val string) {
	s.SetDraftText(sessID, val)
}

func (s *Shell) consoleDraftFor(sessID string) string {
	return s.DraftText(sessID)
}

// setConsoleDraft updates the active session's isolated draft and syncs both
// chat:input and console:input signals via the Unified Draft Bus.
func (s *Shell) setConsoleDraft(val string) {
	s.SetDraftText(s.DraftSessionID(), val)
}

func (s *Shell) setConsoleDraftFor(sessID, val string) {
	s.SetDraftText(sessID, val)
}

func (s *Shell) syncConsoleDraftOnSessionChange(inSig *ui.Signal[string]) {
	s.SyncDraftSignal(inSig)
}

func (s *Shell) closeConsolePopovers() {
	s.console.addMenuOpen = false
	s.console.hubMenuOpen = false
	s.console.attachMenuOpen = false
	iaExt(s).modelPopOpen = false
	s.closePermPop()
	cp := cpUI(s)
	cp.coordModelOpen = false
	cp.moreMenuOpen = false
}

func (s *Shell) closeConsoleOverlays() {
	s.closeConsolePopovers()
	s.console.wbDetailsOpen = false
	s.console.feedOpen = false
	s.console.newWBOpen = false
	s.closeBotCreateModal()
	s.closeBotInspector()
	s.closeCreationModals()
	s.console.reviewConfirmID = 0
	s.console.renamingSessID = ""
	s.console.deleteConfirmKey = ""
	wbE := wbExt(s)
	wbE.modelPopOpen = false
	wbE.ctxPickerOpen = false
	wbE.slashPopOpen = false
	wbE.rewindModalOpen = false
	wbE.scriptModalOpen = false
}

// isConsoleXray reports whether X-Ray architecture slot highlight mode is active.
func (s *Shell) isConsoleXray() bool {
	return s.console.xrayMode
}

func (s *Shell) ensureConsoleToastSig() *ui.Signal[string] {
	if s.console.toastSig == nil {
		s.console.toastSig = ui.NewSignal(s.console.toastMsg)
	}
	return s.console.toastSig
}

// consoleToast shows a transient toast overlay inside the Console window
// reactively via toastSig (ZERO full-window s.invalidate() rebuilds).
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
	s.ensureConsoleToastSig().Set(msg)
	s.noteCalmToast(msg)
	s.invalidate()
	if s.panel != nil {
		time.AfterFunc(2650*time.Millisecond, func() {
			s.onMainNoInv(func() {
				if s.console.toastGen == gen {
					s.console.toastMsg = ""
					s.ensureConsoleToastSig().Set("")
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
	s.closeConsoleOverlays()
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
			Page:      mygo.PageOptions{DevTools: mygo.DevToolsEnabled},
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
		s.console.win.OnFileDrop(func(e *mygo.FileDropEvent) {
			if e != nil {
				s.handleWindowFileDrop(e.Paths, "console")
			}
		})
	}
	bgLaunch := os.Getenv("AGENT_LITE_BG_LAUNCH") == "1" && (source == "startup" || source == "startup-env")
	nonInteractive := bgLaunch || ((source == "cli" || source == "artifact" || source == "module_control") && !macos.IsAppActive())
	if nonInteractive {
		// Never steal focus or jump in front of the user's active browser/video
		// when triggered by background CLI/IPC checks or silent background updates.
		if !s.console.win.IsVisible() {
			s.console.win.ShowInactive()
			macos.SendWindowBack(s.console.win.NativeHandle())
		}
	} else {
		s.console.win.Show()
		s.console.win.Focus()
	}
	s.usage.log("console_open", map[string]any{"source": source})
	s.invalidate()
}

// HideConsole hides the desktop Console window cleanly without quitting Agent Lite.
func (s *Shell) HideConsole() {
	s.closeLightbox()
	s.console.open = false
	s.closeConsoleOverlays()
	s.onConsoleHiddenInlineWidgets()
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
	_ = s.SwitchMode(ModeLite, "console")
}

// StartWorkbenchSession creates a new T3-style Workbench session backed by pi-go
// and switches the Console straight into Mode 3 Workbench.
func (s *Shell) StartWorkbenchSession(title string, workDir ...string) SessionRecord {
	return s.startWorkbenchSession(title, "", workDir...)
}

// startWorkbenchSession creates a workbench session. With anchorProject set it
// tries to anchor the record to that project before the backend is spawned;
// see StartWorkbenchSessionForProject for the fallback.
func (s *Shell) startWorkbenchSession(title, anchorProject string, workDir ...string) SessionRecord {
	s.ensureConsoleState()
	s.rememberBotSession(s.activeSession())
	now := s.data.Now()
	if strings.TrimSpace(title) == "" {
		n := len(s.workbenchSessions()) + 1
		title = fmt.Sprintf(s.tr("工作台会话 %d", "Workbench %d"), n)
	}
	if s.backendFactory == nil {
		s.abortActiveTurnForSwitch()
	}
	prevSessID := s.consoleDraftSessionID()
	if curSig, ok := s.strSigs["console:input"]; ok && curSig != nil {
		s.stashConsoleDraft(prevSessID, curSig.Peek())
	} else {
		s.stashConsoleDraft(prevSessID, s.console.inputDraft)
	}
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
	var wd string
	if len(workDir) > 0 {
		wd = strings.TrimSpace(workDir[0])
	}
	rec := SessionRecord{
		ID:        wbID,
		Kind:      "workbench",
		Title:     strings.TrimSpace(title),
		WorkDir:   wd,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if anchorProject != "" && s.anchorRecordToProject(&rec, anchorProject) {
		rec.MountedProjects = []string{rec.AnchorProject}
	}
	if wd != "" {
		_ = s.bizSetWorkbenchDir(wbID, wd)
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
	s.chat.pendingImages = nil
	s.chat.pendingFiles = nil
	s.chat.queuedCount = 0
	s.chat.sideTaskAnnotations = nil
	s.setComposerComments(nil)
	s.saveSessions()
	s.console.view = cViewChat
	s.console.wbRightOpen = false
	s.closeConsoleOverlays()
	s.setConsoleDraftFor(rec.ID, "")
	s.wbInvalidateGitCache()
	if s.mem != nil {
		_, _ = s.mem.SessionDir(rec.ID)
	}
	targetBackend := s.backendForSession(rec.ID)
	if sc, ok := targetBackend.(agent.SessionController); ok {
		id := rec.ID
		sessTitle := rec.Title
		go func() {
			if f, err := sc.NewSessionFile(sessTitle); err == nil && f != "" {
				s.onMain(func() {
					for i := range s.sess.records {
						if s.sess.records[i].ID == id {
							s.sess.records[i].SessionFile = f
							s.saveSessions()
							break
						}
					}
				})
			}
		}()
	} else if s.backendFactory == nil && targetBackend != nil {
		go targetBackend.NewSession()
	}
	s.refreshWorkbenchDiff()
	s.invalidate()
	return rec
}

func (s *Shell) workbenchSessions() []SessionRecord {
	var out []SessionRecord
	for _, r := range s.sess.records {
		if r.Kind == "workbench" && r.RelationKind != "side_task" && r.RelationKind != "delegated" && !isClaudeProjectInternalRelation(r.RelationKind) && !s.gemSessionGone(r.ID) {
			out = append(out, r)
		}
	}
	return out
}

func (s *Shell) regularSideSessions() []SessionRecord {
	var out []SessionRecord
	for _, r := range s.sess.records {
		if r.ID != mainSessionID && r.Kind != "workbench" && r.Kind != "bot" && r.Kind != "bot_group" && r.RelationKind != "side_task" && r.RelationKind != "delegated" && !isClaudeProjectInternalRelation(r.RelationKind) {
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

func (s *Shell) currentConsoleNavFrame() consoleNavFrame {
	v := s.console.view
	if v == "" || v == cViewOverview {
		v = cViewChat
	}
	return consoleNavFrame{
		view:         v,
		settingsTab:  viewsExt(s).settingsTab,
		builtinAppID: s.console.activeBuiltinAppID,
		projectID:    s.console.activeProjectID,
		moduleID:     s.console.activeModuleID,
		modulePageID: s.console.activeModulePageID,
	}
}

func (s *Shell) pushConsoleNavFrame(f consoleNavFrame) {
	if f.view == "" {
		return
	}
	ia := iaExt(s)
	if n := len(ia.navStack); n > 0 {
		top := ia.navStack[n-1]
		if top == f {
			return
		}
	}
	ia.navStack = append(ia.navStack, f)
	if len(ia.navStack) > 16 {
		ia.navStack = ia.navStack[len(ia.navStack)-16:]
	}
}

func (s *Shell) clearConsoleNavHistory() {
	ia := iaExt(s)
	ia.navStack = nil
	ia.returnView = ""
}

func (s *Shell) canConsoleNavigateBack() bool {
	if s.console.view == "" || s.console.view == cViewChat {
		return false
	}
	ia := iaExt(s)
	return len(ia.navStack) > 0 || s.console.view == cViewSettings || s.console.view == cViewBuiltinApp
}

func (s *Shell) topConsoleNavView() string {
	ia := iaExt(s)
	if n := len(ia.navStack); n > 0 {
		return ia.navStack[n-1].view
	}
	if ia.returnView != "" {
		return ia.returnView
	}
	return ""
}

func (s *Shell) consoleSwitchView(view string) {
	s.ensureConsoleState()
	if view == "" || view == cViewOverview {
		view = cViewChat
	}
	if view == cViewExtensions {
		// The separate 扩展 view is retired: its tabs are Settings pages.
		s.openExtensionsTab("")
		return
	}
	ia := iaExt(s)
	if !ia.navRestoring && s.console.view != "" && s.console.view != view {
		s.pushConsoleNavFrame(s.currentConsoleNavFrame())
		if view == cViewSettings && s.console.view != cViewSettings {
			ia.returnView = s.console.view
		}
	}
	if s.console.view != view {
		s.viewsClearNotice()
	}
	s.console.view = view
	s.closeConsoleOverlays()
	s.invalidate()
}

// leaveConsoleBack pops the Console navigation history stack and restores the
// previous view (e.g. from 后台任务 or 剪贴板 back to 设置 / 应用, and then back to 对话).
func (s *Shell) leaveConsoleBack() {
	ia := iaExt(s)
	leavingSettings := s.console.view == cViewSettings
	var target consoleNavFrame
	if n := len(ia.navStack); n > 0 {
		target = ia.navStack[n-1]
		ia.navStack = ia.navStack[:n-1]
	} else if ia.returnView != "" && ia.returnView != s.console.view {
		target = consoleNavFrame{view: ia.returnView}
		ia.returnView = ""
	} else if s.console.view == cViewBuiltinApp {
		target = consoleNavFrame{view: cViewResources}
	} else {
		target = consoleNavFrame{view: cViewChat}
	}
	if target.view == "" {
		target.view = cViewChat
	}
	if leavingSettings && target.view != cViewSettings {
		ia.returnView = ""
		ia.highlightSettingID = ""
		s.clearConsoleSettingsQuery()
	}
	if target.settingsTab != "" {
		viewsExt(s).settingsTab = canonSettingsTab(target.settingsTab)
	}
	if target.builtinAppID != "" {
		s.console.activeBuiltinAppID = target.builtinAppID
	}
	if target.projectID != "" {
		s.console.activeProjectID = target.projectID
	}
	if target.moduleID != "" {
		s.console.activeModuleID = target.moduleID
		s.console.activeModulePageID = target.modulePageID
	}
	ia.navRestoring = true
	s.consoleSwitchView(target.view)
	ia.navRestoring = false
}

// leaveConsoleSettings exits Settings back to whichever view opened it.
func (s *Shell) leaveConsoleSettings() {
	s.leaveConsoleBack()
}

func (s *Shell) isDeleteConfirmArmed(key string) bool {
	return key != "" && s.console.deleteConfirmKey == key
}

func (s *Shell) armDeleteConfirm(key string) {
	s.console.deleteConfirmKey = key
	s.invalidate()
}

func (s *Shell) clearDeleteConfirm() {
	if s.console.deleteConfirmKey != "" {
		s.console.deleteConfirmKey = ""
		s.invalidate()
	}
}

func (s *Shell) worktreeDeleteWarning(rec SessionRecord) string {
	if strings.TrimSpace(rec.WorktreePath) == "" {
		return ""
	}
	if br := strings.TrimSpace(rec.WorktreeBranch); br != "" {
		return fmt.Sprintf(s.tr("将同时移除 git worktree 与分支 %s", "Will also remove git worktree & branch %s"), br)
	}
	return s.tr("将同时移除关联的 git worktree 与分支", "Will also remove attached git worktree & branch")
}

// renderSidebarDeleteConfirmBar renders compact inline Keep and Confirm controls
// (plus an optional worktree warning) directly below an unclipped sidebar item row.
func (s *Shell) renderSidebarDeleteConfirmBar(keyPrefix, warning string, onConfirm func()) {
	ui.Column().Key(keyPrefix+"-bar").Style(
		style.Width(style.Fill), style.MinWidth(0), style.Padding(5, 8), style.Margin(2, 0, 2, 0),
		style.Radius(10), style.Gap(4), style.Background(theme.SurfaceContainer),
		style.BorderWidth(1), style.BorderColor(theme.ErrBg),
	).Children(func() {
		if strings.TrimSpace(warning) != "" {
			ui.Text(warning).Style(
				style.FontSize(10.5), style.FontWeight(500), style.TextColor(theme.ErrFg),
				style.LineHeight(1.3), style.Width(style.Fill), style.MinWidth(0),
			)
		}
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Text(s.tr("确认删除？", "Delete?")).Style(
				style.FontSize(11), style.FontWeight(600), style.TextColor(theme.ErrFg),
				style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			)
			ui.Row().Key(keyPrefix+"-keep").Style(
				style.Height(22), style.Padding(0, 8), style.Radius(999), style.Align(style.Center),
				style.Background(style.Transparent), style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("保留", "Keep")).Tooltip(s.tr("取消删除", "Keep")).Children(func() {
				ui.Text(s.tr("保留", "Keep")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
			}).OnClick(func() {
				s.clearDeleteConfirm()
			})
			ui.Row().Key(keyPrefix+"-ok").Style(
				style.Height(22), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
				style.Background(theme.ErrBg), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("确认删除", "Confirm delete")).Tooltip(s.tr("确认删除", "Confirm delete")).Children(func() {
				ui.Text(s.tr("确认删除", "Delete")).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.ErrFg), style.SingleLine(true))
			}).OnClick(onConfirm)
		})
	})
}

// renderInlineDeleteConfirmPills renders inline Keep + Confirm controls styled with
// theme.ErrBg and theme.ErrFg (matching provider_settings.go) for card action bars.
func (s *Shell) renderInlineDeleteConfirmPills(keyPrefix, confirmLabel string, compact bool, onConfirm func()) {
	if confirmLabel == "" {
		confirmLabel = s.tr("确认删除", "Delete")
	}
	h := float32(30)
	padH := float32(12)
	fs := float32(12)
	if compact {
		h = 26
		padH = 10
		fs = 11.5
	}
	ui.Row().Key(keyPrefix+"-confirm-wrap").Style(style.Align(style.Center), style.Gap(6), style.NoShrink(true)).Children(func() {
		ui.Row().Key(keyPrefix+"-keep").Style(
			style.Height(h), style.Padding(0, padH), style.Radius(999), style.Align(style.Center),
			style.Background(style.Transparent), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("保留", "Keep")).Tooltip(s.tr("取消删除", "Keep")).Children(func() {
			ui.Text(s.tr("保留", "Keep")).Style(style.FontSize(fs), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
		}).OnClick(func() {
			s.clearDeleteConfirm()
		})
		ui.Row().Key(keyPrefix+"-ok").Style(
			style.Height(h), style.Padding(0, padH), style.Radius(999), style.Align(style.Center),
			style.Background(theme.ErrBg), style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(confirmLabel).Tooltip(confirmLabel).Children(func() {
			ui.Text(confirmLabel).Style(style.FontSize(fs), style.FontWeight(600), style.TextColor(theme.ErrFg), style.SingleLine(true))
		}).OnClick(onConfirm)
	})
}

func (s *Shell) deleteWorkbenchSession(id string) (string, error) {
	if id == "" || id == mainSessionID {
		return "", fmt.Errorf("cannot delete main session")
	}
	// Delete (worktree backup first) before clearing any workbench state: when
	// the backup fails the session stays, and so must its terminals, dir
	// binding and draft.
	backupPatchPath, err := s.deleteSideChat(id)
	if err != nil {
		return backupPatchPath, err
	}
	s.closeAllPTYTabsForSession(id)
	if err := s.bizDeleteWorkbenchDir(id); err != nil {
		log.Printf("console: clear workbench dir for %s: %v", id, err)
	}
	delete(s.console.drafts, id)
	if s.console.renamingSessID == id {
		s.console.renamingSessID = ""
	}
	s.wbInvalidateGitCache()
	return backupPatchPath, nil
}

func (s *Shell) renameWorkbenchSession(id, newTitle string) bool {
	newTitle = strings.TrimSpace(newTitle)
	if id == "" || newTitle == "" {
		return false
	}
	rec := s.sessionByID(id)
	if rec == nil {
		return false
	}
	rec.Title = newTitle
	rec.UpdatedAt = s.data.Now()
	s.saveSessions()
	s.pushSyncedTitle(rec)
	s.console.renamingSessID = ""
	s.consoleToast(fmt.Sprintf(s.tr("已重命名为「%s」", "Renamed to %q"), newTitle))
	return true
}

func isBoundsMaximized(cur, wa rect) bool {
	if wa.Width <= 0 || wa.Height <= 0 {
		return false
	}
	return cur.Width >= wa.Width-24 && cur.Height >= wa.Height-24
}

func consoleCenteredDefaultBounds(wa rect) rect {
	cw := min(consoleDefaultW, max(consoleMinW, wa.Width-80))
	ch := min(consoleDefaultH, max(consoleMinH, wa.Height-70))
	if wa.Width > 0 && cw > wa.Width {
		cw = wa.Width
	}
	if wa.Height > 0 && ch > wa.Height {
		ch = wa.Height
	}
	return rect{
		X:      wa.X + (wa.Width-cw)/2,
		Y:      wa.Y + (wa.Height-ch)/2,
		Width:  cw,
		Height: ch,
	}
}

func consoleNextMaximizeBounds(cur, normal, wa rect, maximized bool) (target, nextNormal rect, nextMaximized bool) {
	if maximized || isBoundsMaximized(cur, wa) {
		if normal.Width >= consoleMinW && normal.Height >= consoleMinH && !isBoundsMaximized(normal, wa) {
			return normal, normal, false
		}
		def := consoleCenteredDefaultBounds(wa)
		return def, def, false
	}
	return wa, cur, true
}

func (s *Shell) consoleToggleMaximize() {
	if s.console.win == nil {
		return
	}
	cur := s.console.win.Bounds()
	d := mygo.Screen.DisplayMatching(cur)
	target, nextNormal, nextMax := consoleNextMaximizeBounds(cur, s.console.normalBounds, d.WorkArea, s.console.maximized)
	s.console.normalBounds = nextNormal
	s.console.maximized = nextMax
	if target.Width > 0 && target.Height > 0 {
		s.console.win.SetBounds(target)
	}
	s.invalidate()
}

// ConsoleView is the root mygo View for the unified native desktop Console + Workbench.
func (s *Shell) ConsoleView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	s.ensureConsoleState()
	s.mountLightbox()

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
	ui.Shortcut(ui.Cmd, ui.KeyK, func() {
		s.toggleExplore()
	})
	ui.Shortcut(ui.Cmd, ui.KeyE, func() {
		s.ZoomUpMode("console-shortcut")
	})
	ui.Shortcut(ui.Cmd|ui.Shift, ui.KeyP, func() {
		s.RestoreAllClickThroughStickers()
	})
	ui.Shortcut(ui.Cmd, ui.Key1, func() {
		s.wbShortcutSelectModel(0)
	})
	ui.Shortcut(ui.Cmd, ui.Key2, func() {
		s.wbShortcutSelectModel(1)
	})
	ui.Shortcut(0, ui.KeyEscape, func() {
		if s.handleDesktopGuideEsc(time.Now()) {
			return
		}
		if s.IsDropPortalOpen() {
			s.CloseDropPortal()
			return
		}
		wbE := wbExt(s)
		// A creation dialog (弹窗卡片) closes first, before anything under it.
		if s.anyCreationModalOpen() {
			s.closeCreationModals()
			s.invalidate()
			return
		}
		if s.console.hubMenuOpen || s.console.addMenuOpen || s.console.wbDetailsOpen ||
			s.console.feedOpen || s.console.newWBOpen || s.botCreateOpen() || s.botInspectorOpen() || s.console.attachMenuOpen || s.console.reviewConfirmID != 0 ||
			s.console.renamingSessID != "" || s.console.deleteConfirmKey != "" || iaExt(s).modelPopOpen || iaExt(s).permPopAnchor != "" || cpUI(s).coordModelOpen || cpUI(s).moreMenuOpen ||
			wbE.modelPopOpen || wbE.ctxPickerOpen || wbE.slashPopOpen || wbE.rewindModalOpen || wbE.scriptModalOpen {
			s.closeConsoleOverlays()
			s.invalidate()
			return
		}
		if s.console.view == cViewProjectDetail {
			st := cpUI(s)
			if st.openThreadID != "" {
				st.openThreadID = ""
				s.invalidate()
				return
			}
			if st.openFileKey != "" {
				st.openFileKey = ""
				s.invalidate()
				return
			}
		}
		// Nothing left to close: Esc stops the open chat's turn.
		if s.console.view == cViewChat {
			s.gemEscStop()
		}
	})

	inSig := s.strSig("console:input", &s.console.inputDraft)
	searchSig := s.strSig("console:search", &s.console.searchInput)
	ui.Watch(func() uint64 { return s.revSig().Get() }, func(_, _ uint64) {
		s.syncConsoleDraftOnSessionChange(inSig)
	})
	if s.console.imFocusSig == nil {
		s.console.imFocusSig = ui.NewSignal(false)
	}
	if s.console.wbFocusSig == nil {
		s.console.wbFocusSig = ui.NewSignal(false)
	}
	imFocusSig := s.console.imFocusSig
	wbFocusSig := s.console.wbFocusSig

	s.ensureConsoleWidths()
	// Subscribe inside the panes. Only visibility changes replace a split,
	// so tool events and message revisions cannot dispose its pressed grip.
	pane := func(render func()) func() {
		return func() {
			ui.Dynamic(func() {
				if s.panel != nil {
					if gid := currentGoroutineID(); gid != 0 {
						s.uiGID.Store(gid)
					}
				}
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				withLookCtx(s.resolveLookCtx(HostBoard, s.currentConsoleViewSeed()), 0, render)
			})
		}
	}
	center := pane(func() {
		switch s.console.view {
		case cViewAttention:
			s.consoleAttentionView()
		case cViewFeed:
			s.consoleFeedView()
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
		case cViewAutomations:
			s.consoleAutomationsView()
		case cViewHooks:
			s.consoleHooksView()
		case cViewSettings:
			s.consoleSettingsView()
		case cViewBuiltinApp:
			s.consoleBuiltinAppView()
		case cViewExtensions: // retired: its tabs are Settings pages
			s.consoleSettingsView()
		case cViewModulePage:
			s.consoleModulePageView()
		default:
			if s.isIMCenterActive() {
				s.consoleIMCenterView()
			} else if s.isWorkbenchSessionActive() {
				s.consoleWorkbenchCenter(inSig, wbFocusSig)
			} else {
				s.consoleChatCenter(inSig, imFocusSig)
			}
		}
	})
	type rightPaneScope struct {
		sessID   string
		isWB     bool
		view     string
		wbOpen   bool
		wbTab    string
		botOpen  bool
		botTab   string
		sideOpen bool
		sideID   string
		doc      *artifactDocState
		liveRev  uint64
	}
	rightScope := ui.NewMemo(func() rightPaneScope {
		rev := s.revSig().Get()
		isWB := s.isWorkbenchSessionActive()
		var doc *artifactDocState
		if s.artifactUI != nil && s.artifactUI.board != nil {
			doc = s.artifactUI.board.doc
		}
		sc := rightPaneScope{
			sessID:   s.activeSessID(),
			isWB:     isWB,
			view:     s.console.view,
			wbOpen:   s.console.wbRightOpen,
			wbTab:    s.console.wbRightTab,
			botOpen:  s.console.rightDrawerOpen,
			botTab:   s.console.rightDrawerTab,
			sideOpen: s.console.sideTaskPaneOpen,
			sideID:   s.console.activeSideTaskID,
			doc:      doc,
		}
		// Keep Workbench Files/Preview completely isolated from center chat/stream
		// revSig rebuilds so sending a message or streaming never tears down the
		// Explorer, flashes Markdown images, or remounts WebViews.
		needsLiveRev := sc.sideOpen || !isWB || (sc.wbTab != "files" && sc.wbTab != "preview")
		if needsLiveRev {
			sc.liveRev = rev
		}
		return sc
	})
	right := func() {
		ui.Dynamic(func() {
			sc := rightScope.Get()
			_ = s.rightRevSig().Get()
			_ = s.themeSig().Get()
			withLookCtx(s.resolveLookCtx(HostBoard, s.currentConsoleViewSeed()), 0, func() {
				s.consoleRightPanel(sc.isWB)
			})
		})
	}
	window := c.Size()
	leftOpen := ui.NewMemo(func() bool {
		_ = s.revSig().Get()
		return s.console.view == cViewChat && s.console.subrailOpen &&
			window.Get().Width >= consoleLeftMin+centerMin+consoleSplitGap+consoleInset
	})
	rightOpen := ui.NewMemo(func() bool {
		_ = s.revSig().Get()
		minWidth := float32(centerMin + consoleRightMin + consoleSplitGap + 2*consoleInset)
		if leftOpen.Get() {
			minWidth += consoleLeftMin + consoleSplitGap - consoleInset
		}
		return s.console.view == cViewChat && s.consoleRightVisible(s.isWorkbenchSessionActive()) &&
			window.Get().Width >= minWidth
	})
	surfaceBg := func() style.Color {
		_ = s.themeSig().Get()
		return theme.Surface
	}
	stage := func(left bool) {
		ui.Column().Key("console-stage").Style(
			style.Width(style.Fill), style.MinWidth(0), style.Height(style.Fill),
			style.Background(surfaceBg), style.Position(style.Relative),
		).Children(func() {
			pane(func() {
				if s.console.hubMenuOpen || s.console.addMenuOpen {
					ui.Box().Key("c-stage-pop-scrim").Style(
						style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
						style.Background(style.Transparent), style.ZIndex(28),
					).OnClick(func() { s.closeConsolePopovers(); s.invalidate() })
				}
			})()
			inset := float32(consoleInset)
			if left {
				inset = 0
			}
			ui.Box().Key("console-body").Style(
				style.Grow(1), style.MinHeight(0), style.MinWidth(0),
				style.Background(func() style.Color {
					_ = s.themeSig().Get()
					return theme.SurfaceLowest
				}), style.Radius(24), style.Overflow(style.Clip),
				style.Margin(0, consoleInset, consoleInset, inset),
			).Children(func() {
				ui.DynamicOn(rightOpen.Get, func(open bool) {
					if open {
						s.consoleRightSplit(center, right)
					} else {
						center()
					}
				})
			})
		})
	}
	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		rootWrap := ui.Box().Key("console-root-wrap").Style(style.Width(style.Fill), style.Height(style.Fill), style.Position(style.Relative))
		rootWrap.Children(func() {
			s.mountConsoleSessionShortcuts(rootWrap)
			ui.Column().Key("console-root").Style(style.Width(style.Fill), style.Height(style.Fill),
				style.Background(surfaceBg), style.Position(style.Relative)).Children(func() {
				pane(func() {
					s.consoleTopBar()
					if s.console.xrayMode {
						s.consoleXrayBanner()
					}
				})()
				ui.Row().Key("console-main-row").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
					ui.DynamicOn(leftOpen.Get, func(left bool) {
						if !left {
							stage(false)
							return
						}
						sidebar := pane(func() { lookDynamic(func() { s.consoleSubrail(searchSig, searchSig.Get()) }) })
						sp := ui.Split(s.console.leftWidth, sidebar, func() { stage(true) }).Gap(consoleSplitGap).Reset(consoleSubrailW)
						sp.Key("console-left-split").Role(ui.RoleGroup).Label(s.tr("调整左侧栏宽度", "Resize left sidebar")).
							Style(style.Width(style.Fill), style.Height(style.Fill)).OnChange(s.scheduleWidthSave)
						ui.Effect(func() {
							reserve := float32(centerMin + consoleInset)
							if rightOpen.Get() {
								reserve += consoleRightMin + consoleSplitGap
							}
							sp.Limits(ui.SplitLimits{FirstMin: consoleLeftMin, FirstMax: consoleLeftMax, SecondMin: reserve})
						})
					})
				})
			})
			pane(func() {
				if s.console.feedOpen {
					s.consoleFeedModal()
				}
				if s.console.newWBOpen {
					s.consoleNewWorkbenchModal()
				}
				s.consoleBotCreateModal()
				s.consoleBotInspector()
				s.consoleIMNewGroupModal()
				if s.console.reviewConfirmID != 0 {
					s.consoleReviewModal()
				}
				if s.IsDropPortalOpen() {
					ui.Box().Key("c-drop-portal-drawer").Style(
						style.Position(style.Absolute), style.Top(62), style.Right(18),
						style.Width(372), style.ZIndex(45),
					).Children(func() {
						s.dropPortalInlineCard(false)
					})
				}
			})()
			s.consoleToastOverlay()
			s.renderSelectionCommentOverlay()
		})
	})
}

// ==================== TOP BAR (QUIET M3E SINGLE-ACCENT CHROME) ====================

func (s *Shell) consoleTopBar() {
	c := ui.Current()
	accent := s.consoleAccent()

	topIconBtn := func(key, label string, ico *ui.SVG, active bool, turn float32, onClick func()) {
		bg, fg := style.Transparent, theme.Ink2
		if active {
			bg, fg = theme.SecContainer, theme.OnSecContainer
		}
		ui.Box().Key(key).Style(
			style.Width(30), style.Height(30), style.Radius(999),
			style.Background(bg), style.Hover(style.Background(func() style.Color {
				if active {
					return bg
				}
				return theme.SurfaceHigh
			}())),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(label).Tooltip(label).Children(func() {
			ist := style.Of(style.FontSize(14.5), style.TextColor(fg), style.Margin(style.AutoMargin))
			if turn != 0 {
				ist = style.Of(ist, style.Hover(style.Rotate(turn)))
			}
			ui.Icon(ico).Style(ist)
		}).OnClick(onClick)
	}

	ui.Column().Key("c-topbar-wrap").Style(style.Width(style.Fill), style.NoShrink(true), style.ZIndex(30)).Children(func() {
		ui.Box().Key("c-topbar-frame").Style(style.Width(style.Fill), style.Height(56), style.Position(style.Relative)).Children(func() {
			ui.Row().Key("c-topbar").Style(
				style.Width(style.Fill), style.Height(56), style.Padding(0, 14), style.Align(style.Center),
				style.Background(style.Transparent), style.NoShrink(true),
			).DragWindow().Children(func() {
				// Left cluster
				ui.Row().Key("c-top-left").Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					// macOS traffic lights on darwin; Windows/Linux render native caption controls on the far right.
					if runtime.GOOS == "darwin" {
						ui.Row().Key("c-dots").Style(style.Gap(7), style.Align(style.Center), style.NoShrink(true), style.Margin(0, 4, 0, 0)).Children(func() {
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
					}

					// Agent Lite 4-Dot Mark (Full circular button)
					ui.Box().Key("c-brand").Style(
						style.Width(30), style.Height(30), style.Radius(999),
						style.Background(theme.SurfaceContainer), style.Hover(style.Background(theme.SurfaceHigh)),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label("Agent Lite").Tooltip(s.tr("返回主聊天", "Back to Main Chat")).Children(func() {
						ui.Box().Style(style.Margin(style.AutoMargin)).Children(func() {
							ui.Dynamic(func() {
								_ = streamExt(s).runningSig.Get()
								if id := s.activeSessID(); s.isSessionActivelyRunning(id) {
									s.renderAgentActivityOrb("c-brand-orb", id, 22)
								} else {
									theme.Mark(5.5, false, c.Now())
								}
							})
						})
					}).OnClick(func() {
						imRT(s).subrailTab = "chats"
						s.switchSession(mainSessionID)
						s.consoleSwitchView(cViewChat)
					})

					// Single unified Subrail toggle button
					subOn := s.console.view == cViewChat && s.console.subrailOpen
					topIconBtn("c-subrail-btn", s.tr("展开 / 收起会话栏 (⌘B)", "Toggle Sidebar (⌘B)"), iconSidebar, subOn, 0, func() {
						if s.console.view != cViewChat {
							s.console.subrailOpen = true
							s.consoleSwitchView(cViewChat)
							return
						}
						s.console.subrailOpen = !s.console.subrailOpen
						s.invalidate()
					})

					// Always-visible icon-only Back button (<-) whenever navigated into Settings, Apps, Tasks, or sub-views
					if s.canConsoleNavigateBack() {
						ui.Box().Key("c-settings-back-btn").Style(
							style.Width(28), style.Height(28), style.Radius(999),
							style.Background(theme.SurfaceContainer),
							style.Hover(style.Background(theme.SurfaceHigh)),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(s.tr("← 返回", "← Back")).Tooltip(s.tr("返回上一页", "Back to previous page")).Children(func() {
							ui.Icon(lucide.ArrowLeft()).Style(
								style.FontSize(15), style.TextColor(theme.Ink), style.Margin(style.AutoMargin),
							)
						}).OnClick(func() {
							s.leaveConsoleBack()
						})
					}

					// Subtle active session title (omitted in Workbench where Breadcrumb already displays it)
					titleTxt := s.consoleHeaderTitle()
					if titleTxt != "" && !(s.console.view == cViewChat && s.isWorkbenchSessionActive()) {
						ui.Text(titleTxt).Style(
							style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2),
							style.SingleLine(true), style.MaxWidth(150),
						)
					}
				})

				ui.Spacer()

				// Right cluster — clean pure-icon utilities (Bell = My Attention, RSS = Standalone Feed, Search ⌘K, Skin, Settings)
				ui.Row().Key("c-top-right").Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true), style.Justify(style.End)).Children(func() {
					// Click-through reference sticker restore pill (shown only when stickers are click-through)
					if ct := len(s.ClickThroughStickers()); ct > 0 {
						lbl := fmt.Sprintf(s.tr("恢复贴纸 (%d)", "Restore Stickers (%d)"), ct)
						ui.Row().Key("c-sticker-restore-btn").Style(
							style.Height(28), style.Padding(0, 10), style.Radius(999), style.Gap(5),
							style.Align(style.Center), style.Background(accent.Primary),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(lbl).Tooltip(s.tr("恢复所有鼠标穿透贴纸的可交互状态 (⌘⇧P)", "Restore interaction on click-through stickers (⌘⇧P)")).Children(func() {
							ui.Icon(lucide.Pin()).Style(style.FontSize(12), style.TextColor(accent.OnPrimary))
							ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(accent.OnPrimary), style.SingleLine(true))
						}).OnClick(func() {
							s.RestoreAllClickThroughStickers()
						})
					}

					// Temporary Material Tray / Adaptive Drop Portal drawer button
					trayOpen := s.IsDropPortalOpen()
					trayCnt := s.TrayCount()
					trayBg, trayFg := style.Transparent, theme.Ink2
					if trayOpen || trayCnt > 0 {
						trayBg, trayFg = theme.SecContainer, theme.OnSecContainer
					}
					ui.Box().Key("c-portal-btn").Style(
						style.Width(30), style.Height(30), style.Radius(999), style.Position(style.Relative),
						style.Background(trayBg), style.Hover(style.Background(func() style.Color {
							if trayOpen {
								return trayBg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(s.tr("收集筐 / 任意门", "Drop Portal / Material Tray")).Tooltip(s.tr("收集筐 / 任意门：暂存多份素材后合并发送", "Drop Portal / Material Tray")).Children(func() {
						ui.Icon(lucide.Inbox()).Style(style.FontSize(14.5), style.TextColor(trayFg), style.Margin(style.AutoMargin))
						if trayCnt > 0 {
							ui.Box().Key("c-portal-badge").Style(
								style.Position(style.Absolute), style.Top(4), style.Right(4),
								style.Width(6), style.Height(6), style.Radius(3),
								style.Background(accent.Primary),
							)
						}
					}).OnClick(s.ToggleDropPortal)

					// Bell icon ONLY — dedicated 「需要我」 (My Attention: approvals, paused bg tasks, unread replies)
					attnActive := s.console.view == cViewAttention
					attnCount := s.attentionCount()
					attnBg, attnFg := style.Transparent, theme.Ink2
					if attnActive {
						attnBg, attnFg = theme.SecContainer, theme.OnSecContainer
					}
					ui.Box().Key("c-attn-btn").Style(
						style.Width(30), style.Height(30), style.Radius(999), style.Position(style.Relative),
						style.Background(attnBg), style.Hover(style.Background(func() style.Color {
							if attnActive {
								return attnBg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(s.tr("需要我", "My Attention")).Tooltip(s.tr("需要我处理的确认、后台暂停与协作提醒", "My Attention: approvals, alerts & unread")).Children(func() {
						ui.Icon(lucide.Bell()).Style(style.FontSize(14.5), style.TextColor(attnFg), style.Margin(style.AutoMargin))
						if attnCount > 0 {
							ui.Box().Key("c-attn-badge").Style(
								style.Position(style.Absolute), style.Top(5), style.Right(5),
								style.Width(6), style.Height(6), style.Radius(3),
								style.Background(accent.Primary),
							)
						}
					}).OnClick(func() {
						if attnActive {
							s.consoleSwitchView(cViewChat)
						} else {
							s.consoleSwitchView(cViewAttention)
						}
					})

					// Feed icon ONLY — standalone 「动态」 view backed by scheduled monitoring tasks (decoupled from 待办)
					feedActive := s.console.view == cViewFeed
					feedUnread := s.feedUnreadBadgeCount()
					feedBg, feedFg := style.Transparent, theme.Ink2
					if feedActive {
						feedBg, feedFg = theme.SecContainer, theme.OnSecContainer
					}
					ui.Box().Key("c-feed-btn").Style(
						style.Width(30), style.Height(30), style.Radius(999), style.Position(style.Relative),
						style.Background(feedBg), style.Hover(style.Background(func() style.Color {
							if feedActive {
								return feedBg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(s.tr("动态", "Feed")).Tooltip(s.tr("动态（定时监控推送与信息源）", "Feed (scheduled monitoring updates)")).Children(func() {
						ui.Icon(lucide.Rss()).Style(style.FontSize(14.5), style.TextColor(feedFg), style.Margin(style.AutoMargin))
						if feedUnread > 0 {
							ui.Box().Key("c-feed-badge").Style(
								style.Position(style.Absolute), style.Top(5), style.Right(5),
								style.Width(6), style.Height(6), style.Radius(3),
								style.Background(accent.Primary),
							)
						}
					}).OnClick(func() {
						s.closeConsolePopovers()
						if feedActive {
							s.consoleSwitchView(cViewChat)
						} else {
							s.consoleSwitchView(cViewFeed)
						}
					})

					// Visible Global Search (⌘K / Ctrl+K) pill
					ui.Row().Key("c-cmdk-btn").Style(
						style.Height(30), style.Padding(0, 9), style.Radius(999), style.Gap(5),
						style.Align(style.Center), style.Background(theme.SurfaceContainer),
						style.Hover(style.Background(theme.SurfaceHigh)),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(s.tr("全局搜索", "Global Search")).Tooltip(s.tr("全局检索设置、工具、文档与对话 (⌘K)", "Search settings, tools, files & chats (⌘K)")).Children(func() {
						ui.Icon(iconSearch).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
						ui.Text(cmdKey("K")).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
					}).OnClick(func() {
						s.toggleExplore()
					})

					// Quick mode step: switch to floating L2 Chat (⌘E)
					topIconBtn("c-tochat", s.tr("切换到悬浮 Chat (⌘E)", "Switch to Floating Chat (⌘E)"), iconShrink, false, 0, func() {
						_ = s.SwitchMode(ModeChat, "console")
					})

					// Quick Skin Cycle (Paper -> SoftDark -> Dark -> Paper) via unified ApplyThemeSkin
					isDark := theme.IsDark()
					skinIcon := lucide.Moon()
					skinTip := s.tr("切换至柔暗模式", "Switch to Soft Dark")
					if theme.Skin() == theme.SkinSoftDark {
						skinTip = s.tr("切换至深墨模式", "Switch to Dark Ink")
					} else if isDark {
						skinIcon = lucide.Sun()
						skinTip = s.tr("切换至纸面模式", "Switch to Paper")
					}
					topIconBtn("c-skin", skinTip, skinIcon, false, 0, func() {
						next := theme.SkinSoftDark
						switch theme.Skin() {
						case theme.SkinSoftDark:
							next = theme.SkinDark
						case theme.SkinDark:
							next = theme.SkinPaper
						}
						_ = s.ApplyThemeSkin(next)
					})

					// Settings button
					topIconBtn("c-settings", s.tr("设置", "Settings"), iconGear, s.console.view == cViewSettings, 90, func() {
						s.consoleSwitchView(cViewSettings)
					})

					// Windows / Linux native top-right caption controls (Minimize to Lite, Maximize/Restore, Hide/Close).
					if runtime.GOOS != "darwin" {
						ui.Row().Key("c-win-caption").Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true), style.Margin(0, 0, 0, 4)).Children(func() {
							capBtn := func(k, lbl string, ic *ui.SVG, isClose bool, fn func()) {
								hoverBg := theme.SurfaceHigh
								hoverFg := theme.Ink
								if isClose {
									hoverBg = style.Hex("#E81123")
									hoverFg = style.Hex("#FFFFFF")
								}
								ui.Box().Key(k).Group().Style(
									style.Width(32), style.Height(28), style.Radius(7),
									style.Align(style.Center), style.Justify(style.Center),
									style.Cursor(style.CursorPointer),
									style.Hover(style.Background(hoverBg)),
								).Role(ui.RoleButton).Label(lbl).Tooltip(lbl).OnClick(fn).Children(func() {
									ui.Icon(ic).Style(
										style.FontSize(13.5), style.TextColor(theme.Ink2),
										style.GroupHover(style.TextColor(hoverFg)),
										style.Margin(style.AutoMargin),
									)
								})
							}
							capBtn("c-min", s.tr("切换至轻浮窗", "Switch to Lite"), lucide.Minus(), false, s.SwitchToLiteFromConsole)
							capBtn("c-max", s.tr("最大化 / 还原", "Zoom Window"), lucide.Square(), false, s.consoleToggleMaximize)
							capBtn("c-close", s.tr("隐藏控制台", "Hide Console"), iconClose, true, s.HideConsole)
						})
					}
				})
			})

			// True mathematical center overlay for primary navigation wrapped in a
			// crisp pill bubble — stays fixed dead-center regardless of sidebar state.
			ui.Row().Key("c-center-overlay").Style(
				style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Left(0), style.Right(0),
				style.Align(style.Center), style.Justify(style.Center), style.ZIndex(40),
			).PassThrough(true).Children(func() {
				ui.Box().Key("c-center-nav-wrap").Style(style.Position(style.Relative), style.NoShrink(true)).Children(func() {
					ui.Row().Key("c-center-nav").Style(
						style.Padding(3, 4), style.Gap(2), style.Radius(999),
						style.Background(theme.SurfaceContainer),
						style.BorderWidth(1), style.BorderColor(theme.Line),
						style.Align(style.Center), style.NoShrink(true),
					).Children(func() {
						navPill := func(id, label string, active bool, dot bool, onClick func()) {
							bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
							if active {
								bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
							}
							hoverBg := theme.SurfaceHigh
							if active {
								hoverBg = bg
							}
							st := style.Of(
								style.Height(30), style.Padding(0, 12), style.Radius(999), style.Gap(5),
								style.Align(style.Center), style.Background(bg),
								style.Hover(style.Background(hoverBg)),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							)
							ui.Row().Key("cnav-" + id).Style(st).Role(ui.RoleButton).Label(label).Children(func() {
								ui.Text(label).Style(style.FontSize(13), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
								if dot {
									ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(accent.Primary))
								}
								if id == "chat" {
									ui.DynamicOn(func() string {
										_ = s.anyActivitySig().Get()
										runID, ok := s.anySessionActivelyRunning()
										if !ok {
											return ""
										}
										return runID
									}, func(runID string) {
										if runID != "" {
											s.renderAgentActivityOrb("cnav-chat-orb", runID, 16)
										}
									})
								}
							}).OnClick(onClick)
						}

						navPill("chat", s.tr("对话", "Chat"), s.console.view == cViewChat, false, func() {
							s.clearConsoleNavHistory()
							s.consoleSwitchView(cViewChat)
						})
						navPill("projects", s.tr("项目", "Projects"), s.console.view == cViewProjects || s.console.view == cViewProjectDetail, false, func() {
							s.clearConsoleNavHistory()
							s.consoleSwitchView(cViewProjects)
						})

						// Hub dropdown chevron button (待办 / 文件 / 点子 / 日程 / 定时任务 / Hooks / 技能 / 资源库)
						hubActive := s.isConsoleHubView()
						hubLabel := s.consoleHubLabel()
						hubBg, hubFg := style.Transparent, theme.Ink2
						if hubActive {
							hubBg, hubFg = theme.SecContainer, theme.OnSecContainer
						} else if s.console.hubMenuOpen {
							hubBg, hubFg = theme.SurfaceHigh, theme.Ink
						}
						hubHover := theme.SurfaceHigh
						if hubActive {
							hubHover = hubBg
						}
						hubSt := style.Of(
							style.Height(30), style.Padding(0, 9), style.Radius(999), style.Gap(4),
							style.Align(style.Center), style.Background(hubBg),
							style.Hover(style.Background(hubHover)),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						)
						ui.Row().Key("cnav-hub").Style(hubSt).Role(ui.RoleButton).Label(s.tr("更多模块", "More")).Children(func() {
							if hubLabel != "" {
								ui.Text(hubLabel).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(hubFg), style.SingleLine(true))
							}
							ui.Icon(lucide.ChevronDown()).Style(style.FontSize(13), style.TextColor(hubFg))
						}).OnClick(func() {
							next := !s.console.hubMenuOpen
							s.closeConsolePopovers()
							s.console.hubMenuOpen = next
							s.invalidate()
						})
					})

					// Right-anchored Hub Popover directly underneath ⌄
					if s.console.hubMenuOpen {
						s.consoleHubPopover()
					}
				})
			})
		})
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
	case cViewInbox, cViewFiles, cViewIdeas, cViewTasks, cViewCalendar, cViewSkills, cViewResources, cViewAutomations, cViewHooks, cViewBuiltinApp, cViewExtensions, cViewModulePage:
		return true
	}
	return false
}

func (s *Shell) consoleHubLabel() string {
	switch s.console.view {
	case cViewInbox:
		return s.tr("待办", "Todos")
	case cViewFiles:
		return s.tr("文件", "Files")
	case cViewIdeas:
		return s.tr("点子", "Ideas")
	case cViewTasks:
		return s.tr("后台任务", "Tasks")
	case cViewCalendar:
		return s.tr("日程", "Calendar")
	case cViewSkills:
		return s.tr("技能", "Skills")
	case cViewResources:
		return s.tr("成果库", "Artifacts")
	case cViewAutomations:
		return s.tr("任务", "Tasks")
	case cViewHooks:
		return s.tr("Hooks", "Hooks")
	case cViewExtensions:
		return s.tr("扩展", "Extensions")
	case cViewModulePage:
		if mod, ok := s.moduleRegistry().Lookup(s.console.activeModuleID); ok {
			for _, pg := range mod.Pages {
				if pg.ID == s.console.activeModulePageID {
					return pg.Title
				}
			}
			return mod.Name
		}
		return s.tr("扩展", "Extensions")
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
	lk := curLook()
	ui.Column().Key("c-hub-pop").Style(
		style.Position(style.Absolute), style.Top(44), style.Right(0),
		style.ZIndex(60),
	).Children(func() {
		ui.Column().Key("c-hub-card").Style(
			style.Width(204), style.Padding(6), style.Radius(lk.ROuter), style.Gap(2),
			style.Background(lk.Tile),
			style.BorderWidth(lk.TileBorderW), style.BorderColor(lk.TileBorder),
			style.Shadow(theme.PopShadow),
		).Children(func() {
			row := func(id, label string, ico *ui.SVG, badge string) {
				active := s.console.view == id
				bg, fg, fw := style.Transparent, theme.Ink, style.Weight(500)
				if active {
					bg, fg, fw = lk.TonalBg, lk.TonalFg, style.Weight(600)
				}
				hoverBg := lk.RowHover
				if active {
					hoverBg = bg
				}
				seedDot := theme.Seed(consoleViewSeed(id)).Primary
				ui.Row().Key("hub-"+id).Style(
					style.Height(34), style.Padding(0, 10), style.Radius(lk.RInner), style.Gap(8), style.Align(style.Center),
					style.Background(bg), style.Hover(style.Background(hoverBg)),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(label).Children(func() {
					ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(seedDot), style.NoShrink(true))
					ui.Icon(ico).Style(style.FontSize(14), style.TextColor(func() style.Color {
						if active {
							return fg
						}
						return theme.Ink2
					}()), style.NoShrink(true))
					ui.Text(label).Style(style.FontSize(13), style.FontWeight(fw), style.TextColor(fg), style.Grow(1), style.SingleLine(true))
					if badge != "" {
						ui.Box().Style(style.Padding(1, 6), style.Radius(999), style.Background(lk.TonalBg)).Children(func() {
							ui.Text(badge).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(lk.TonalFg))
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
			autoCnt := ""
			if s.data != nil && s.data.Schedules != nil {
				if n := len(s.data.Schedules.List(false)); n > 0 {
					autoCnt = fmt.Sprint(n)
				}
			}
			ibxCnt := ""
			if n := s.consolePendingCount(); n > 0 {
				ibxCnt = fmt.Sprint(n)
			}
			row(cViewInbox, s.tr("待办", "Todos"), lucide.Inbox(), ibxCnt)
			row(cViewFiles, s.tr("文件", "Files"), lucide.FolderOpen(), "")
			row(cViewIdeas, s.tr("点子", "Ideas"), lucide.Lightbulb(), ideasCnt)
			row(cViewCalendar, s.tr("日程", "Calendar"), lucide.Calendar(), calCnt)
			row(cViewAutomations, s.tr("任务", "Tasks"), lucide.Clock(), autoCnt)
			row(cViewResources, s.tr("成果库", "Artifacts"), lucide.Layers(), "")

			// Dynamically mounted Agent Lite Module dedicated pages (when installed)
			if modPages := s.moduleRegistry().ActivePages(); len(modPages) > 0 {
				ui.Box().Key("hub-div-mod").Style(style.Height(1), style.Margin(3, 6), style.Background(lk.Divider))
				for _, mp := range modPages {
					mp := mp
					active := s.console.view == cViewModulePage && s.console.activeModuleID == mp.Module.ID && s.console.activeModulePageID == mp.Page.ID
					bg, fg, fw := style.Transparent, theme.Ink, style.Weight(500)
					if active {
						bg, fg, fw = lk.TonalBg, lk.TonalFg, style.Weight(600)
					}
					hoverBg := lk.RowHover
					if active {
						hoverBg = bg
					}
					modDot := theme.Seed(s.moduleSeed(mp.Module)).Primary
					ui.Row().Key("hub-mod-"+mp.Module.ID+"-"+mp.Page.ID).Style(
						style.Height(34), style.Padding(0, 10), style.Radius(lk.RInner), style.Gap(8), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(hoverBg)),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(mp.Page.Title).Children(func() {
						ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(modDot), style.NoShrink(true))
						ui.Icon(lucide.Blocks()).Style(style.FontSize(14), style.TextColor(theme.Ink2), style.NoShrink(true))
						ui.Text(mp.Page.Title).Style(style.FontSize(13), style.FontWeight(fw), style.TextColor(fg), style.Grow(1), style.SingleLine(true))
					}).OnClick(func() {
						s.console.activeModuleID = mp.Module.ID
						s.console.activeModulePageID = mp.Page.ID
						s.consoleSwitchView(cViewModulePage)
					})
				}
			}
		})
	})
}

// ==================== LEFT SUBRAIL (MAIN CHAT + WORKBENCH GROUP + SIDE CHATS) ====================

const (
	subrailGap     = 6.0  // between the rows above the list
	subrailMainGap = 13.0 // search → 主聊天 and 主聊天 → divider
	subrailAddSize = 24.0
)

// openNewWorkbenchModal opens the dialog, with folder filled in when it comes
// from a folder group.
func (s *Shell) openNewWorkbenchModal(folder string) {
	s.closeConsoleOverlays()
	s.console.newWBOpen = true
	s.console.newWBErr = ""
	s.console.newWBRunner = botroster.RunnerLocal
	s.setStr("console:newwb-name", &s.console.newWBName, "")
	s.setStr("console:newwb-workdir", &s.console.newWBWorkDir, folder)
	s.invalidate()
}

// subrailHairline separates the workbench block from the chats around it.
func subrailHairline(key string) {
	ui.Box().Key(key).Style(style.Height(1), style.Margin(5, 8, 5, 10), style.Background(theme.Line), style.NoShrink(true))
}

// renderSubrailAddMenu is the "+" menu. It hangs from the divider.
func (s *Shell) renderSubrailAddMenu() {
	accent := s.consoleAccent()
	ui.Column().Key("c-add-pop").Style(
		style.Position(style.Absolute), style.Top(16), style.Left(0), style.Right(0), style.ZIndex(41),
		style.Padding(6), style.Radius(16), style.Gap(2),
		style.Background(theme.SurfaceContainer),
		style.Shadow(theme.PopShadow),
		radixPopoverMotion(1, 0, -6),
	).Children(func() {
		addOpt := func(k, title, sub string, ico *ui.SVG, fn func()) {
			ui.Row().Key(k).Style(
				style.Padding(7, 8), style.Radius(10), style.Gap(8), style.Align(style.Center),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(title).Children(func() {
				ui.Box().Style(style.Width(26), style.Height(26), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
					ui.Icon(ico).Style(style.FontSize(13), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(title).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
					ui.Text(sub).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
			}).OnClick(fn)
		}
		addOpt("add-side", s.tr("新聊天", "New Chat"), s.tr("本地 · 轻量对话与日常协作", "Local · lightweight chat thread"), lucide.MessageSquare(), func() {
			s.console.addMenuOpen = false
			s.startSideChat("", "")
			s.consoleSwitchView(cViewChat)
		})
		if s.hasConfiguredTeamServer() {
			addOpt("add-cloud-side", s.tr("新云端聊天", "New Cloud Chat"), s.tr("云端 · 托管在团队服务端", "Cloud · hosted on Team Server"), lucide.Cloud(), func() {
				s.console.addMenuOpen = false
				s.startSideChat("", "")
				if rec := s.activeSession(); rec != nil && rec.ID != mainSessionID {
					s.resetScope(rec, control.SyncModeServer)
					s.saveSessions()
				}
				s.consoleSwitchView(cViewChat)
			})
		}
		if s.botSvc != nil {
			addOpt("add-bots", s.tr("Bot & 群聊", "Bots & Groups"), s.tr("新建专职 Bot 或组建群聊", "New specialist Bot or Bot group"), lucide.Bot(), func() {
				s.openCreateBotModal()
			})
		}
	})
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

func (s *Shell) consoleSubrail(searchSig *ui.Signal[string], rawQ string) {
	accent := s.consoleAccent()
	inMain := s.isMainSession()
	wbs := s.workbenchSessions()
	sides := s.regularSideSessions()
	s.console.searchInput = rawQ
	q := strings.ToLower(strings.TrimSpace(rawQ))

	// Precompute filtered workbench sessions & side chats.
	// Workbench sessions are grouped under a quiet, unpinned "工作台" tab
	// ordered chronologically alongside side chats by its latest UpdatedAt.
	matchesSearch := func(r SessionRecord) bool {
		if q == "" {
			return true
		}
		if strings.Contains(strings.ToLower(r.Title), q) {
			return true
		}
		if r.Kind == "workbench" && strings.Contains(strings.ToLower(s.workbenchFolder(&r)), q) {
			return true
		}
		for _, ch := range s.delegatedChildrenOf(r.ID) {
			if strings.Contains(strings.ToLower(ch.Title+" "+ch.Preview), q) {
				return true
			}
		}
		return false
	}
	var filteredWBs []SessionRecord
	wbUnread := 0
	var wbLatestTime time.Time
	for _, wb := range wbs {
		if wb.Unread {
			wbUnread++
		}
		if wb.UpdatedAt.After(wbLatestTime) {
			wbLatestTime = wb.UpdatedAt
		}
		if matchesSearch(wb) {
			filteredWBs = append(filteredWBs, wb)
		}
	}
	sort.SliceStable(filteredWBs, func(i, j int) bool {
		a, b := filteredWBs[i], filteredWBs[j]
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		return a.ID > b.ID
	})

	type sidebarEntry struct {
		isWBGroup bool
		side      SessionRecord
		sortTime  time.Time
	}
	var entries []sidebarEntry
	wbTabVisible := q == "" || len(filteredWBs) > 0 || strings.Contains(strings.ToLower(s.tr("工作台", "Workbench")), q)
	if wbTabVisible {
		entries = append(entries, sidebarEntry{isWBGroup: true, sortTime: wbLatestTime})
	}
	var filteredSides []SessionRecord
	for _, side := range sides {
		if matchesSearch(side) {
			filteredSides = append(filteredSides, side)
			entries = append(entries, sidebarEntry{side: side, sortTime: side.UpdatedAt})
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if !a.sortTime.Equal(b.sortTime) {
			return a.sortTime.After(b.sortTime)
		}
		if a.isWBGroup != b.isWBGroup {
			// When timestamps tie (e.g. empty workbench), keep normal chats ahead (never pin workbench at top).
			return !a.isWBGroup
		}
		return a.side.ID > b.side.ID
	})
	effAgentName := ResolveMachineAgentName()
	if s.settings != nil {
		effAgentName = s.settings.get().EffectiveAgentName()
	}
	mainMatches := q == "" || strings.Contains(strings.ToLower(s.tr("主聊天", "Main Chat")+" "+effAgentName+" chief"), q)
	mainUnread := s.consoleMainUnreadCount()
	coordBadge := s.activeCoordBadgeCount()
	mainShared := false
	if mainRec := s.mainSession(); mainRec != nil && len(normalizedMounts(mainRec)) > 0 {
		mainShared = true
	} else if s.a2aNode != nil && s.a2aNode.Status().OnlinePeers > 0 {
		mainShared = true
	}
	sharedDotColor := theme.Seed(theme.SeedTeal).Primary

	s.resetQuickSidebarTargets()
	ui.Row().Key("c-subrail-wrap").Style(style.Width(style.Fill), style.Height(style.Fill), style.NoShrink(true)).Children(func() {
		subrailCol := ui.Column().Key("c-subrail").Style(
			style.Width(style.Fill), style.Height(style.Fill),
			style.Background(theme.Surface),
			style.Padding(2, 4, 12, 10), style.Gap(subrailGap), style.NoShrink(true),
			style.Position(style.Relative),
		)
		s.applyTahoeSidebarGlass(subrailCol, s.console.win)
		subrailCol.Children(func() {
			// Top row: Search bar (SurfaceContainer pill, zero border)
			ui.Row().Key("c-sr-top").Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				ui.Row().Key("c-sr-search").Style(
					style.Grow(1), style.MinWidth(0),
					style.Height(36), style.Padding(0, 10, 0, 13), style.Radius(999), style.Gap(6),
					style.Align(style.Center), style.Background(theme.SurfaceContainer),
				).Children(func() {
					ui.Icon(iconSearch).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
					ui.TextInput(searchSig).Placeholder(s.tr("搜索会话或工作台", "Search threads")).Style(
						style.Grow(1), style.MinWidth(0), style.FontSize(12.5),
						style.Background(style.Transparent), style.BorderWidth(0), style.Padding(0),
					)
					if rawQ != "" {
						ui.Box().Key("c-sr-clear").Style(
							style.Width(18), style.Height(18), style.Radius(9),
							style.Hover(style.Background(theme.SurfaceHigh)),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(s.tr("清除搜索", "Clear search")).Children(func() {
							ui.Icon(iconClose).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
						}).OnClick(func() {
							s.setStr("console:search", &s.console.searchInput, "")
							s.invalidate()
						})
					}
				})
			})

			if tabMode := s.renderSubrailIMModeTabs(); tabMode != "chats" {
				s.renderIMSubrailBody(rawQ)
				return
			}

			// Main Chat item (MD3 SecContainer pill indicator)
			if mainMatches {
				mainBg, mainFg, mainIconFg, mainFw := style.Transparent, theme.Ink, theme.Ink2, style.Weight(500)
				if inMain {
					mainBg, mainFg, mainIconFg, mainFw = theme.SecContainer, theme.OnSecContainer, theme.OnSecContainer, style.Weight(600)
				}
				mainHover := theme.SurfaceHigh
				if inMain {
					mainHover = mainBg
				}
				mainSt := style.Of(
					style.MinHeight(44), style.Padding(8, 13), style.Radius(999), style.Gap(10), style.Align(style.Center),
					style.Margin(subrailMainGap-subrailGap, 0, 0, 0),
					style.Background(mainBg),
					style.Hover(style.Background(mainHover)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				)
				mainSlot := s.registerQuickSidebarTarget(mainSessionID)
				mainRow := ui.Row().Key("c-sr-main").Style(mainSt).Role(ui.RoleButton).Label(s.tr("主聊天", "Main Chat")).Children(func() {
					// Holding ⌘ puts the row's jump number where its icon is: nothing moves.
					s.holdCmdIcon(mainSlot, 16, func() {
						ui.Icon(lucide.MessageSquare()).Style(style.FontSize(15), style.TextColor(mainIconFg), style.NoShrink(true))
					})
					// Optical vertical centering: Latin cap-height on line 1 + CJK descent padding on line 2
					// biases the ink bounding box ~2.5px upward; top 3px compensation aligns ink dead-center.
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1.5), style.Padding(1.5, 0, 0, 0), style.Justify(style.Center)).Children(func() {
						ui.Text(effAgentName).Style(
							style.FontSize(13), style.FontWeight(mainFw), style.LineHeight(1.18), style.TextColor(mainFg), style.SingleLine(true),
						)
						ui.Text(s.tr("主聊天", "Main Chat")).Style(
							style.FontSize(11), style.LineHeight(1.15), style.TextColor(theme.Ink3), style.SingleLine(true),
						)
					})
					if coordBadge > 0 {
						ui.Box().Key("c-sr-main-coord").Style(
							style.Padding(1, 6), style.Radius(999),
							style.Background(theme.SurfaceContainer), style.NoShrink(true),
						).Tooltip(s.tr("在途跨 Bot 协同任务", "Active Multi-Bot coordination")).Children(func() {
							ui.Text(fmt.Sprint(coordBadge)).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
						})
					}
					if mainShared {
						ui.Box().Key("c-sr-main-shared").Style(
							style.Width(6), style.Height(6), style.Radius(3),
							style.Background(sharedDotColor), style.NoShrink(true),
						).Tooltip(s.tr("已关联团队/项目上下文", "Shared / project linked"))
					}
					if mainUnread > 0 {
						// The unread badge pings four times, then rests (keyed by session).
						s.attentionPing(mainSessionID, ui.Box().Key("c-sr-main-unread").Style(
							style.Padding(1, 6), style.Radius(999),
							style.Background(accent.Container), style.NoShrink(true),
						).Children(func() {
							ui.Text(fmt.Sprint(mainUnread)).Style(style.FontSize(11), style.FontWeight(500), style.FontFeatures("tnum"), style.TextColor(accent.OnContainer))
						}), theme.Ink2)
					}
					s.renderRowLiveDot(mainSessionID)
				}).OnClick(func() {
					s.switchSession(mainSessionID)
					s.consoleSwitchView(cViewChat)
				})
				s.attachSidebarLamp("sr:main", 999, mainRow)
			}

			// Transparent scrim inside subrail when Add popover is open so clicking
			// anywhere else in the subrail dismisses it (c-sr-div, with "+" and the menu, sits at ZIndex 40).
			if s.console.addMenuOpen {
				ui.Box().Key("c-add-sr-scrim").Style(
					style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
					style.Background(style.Transparent), style.ZIndex(28),
				).OnClick(func() {
					s.closeConsolePopovers()
					s.invalidate()
				})
			}

			// The divider is one pixel of layout. Its "+" and the menu float over
			// it, so neither moves 主聊天 or the list below.
			ui.Box().Key("c-sr-div").Style(
				style.Height(1), style.Margin(subrailMainGap-subrailGap, 2, 8, 10), style.NoShrink(true),
				style.Position(style.Relative), style.ZIndex(40),
			).Children(func() {
				ui.Box().Key("c-sr-line").Style(style.Height(1), style.Margin(0, subrailAddSize+8, 0, 0), style.Background(theme.Line))
				ui.Box().Key("c-sr-add-slot").Style(
					style.Position(style.Absolute), style.Top((1-subrailAddSize)/2), style.Right(0),
					style.Width(subrailAddSize), style.Height(subrailAddSize),
				).Children(func() {
					iconBtn("c-sr-add", s.tr("新建聊天或 Bot", "New Chat or Bot"), iconPlus, iconStyle{
						size: subrailAddSize, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 13,
						on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: s.console.addMenuOpen,
					}).OnClick(func() {
						next := !s.console.addMenuOpen
						s.closeConsolePopovers()
						s.console.addMenuOpen = next
						s.invalidate()
					})
				})
				if s.console.addMenuOpen {
					s.renderSubrailAddMenu()
				}
			})

			// Scrollable thread list (Working N + Bots & Groups + Side chats + unpinned quiet "工作台" collapsible tab)
			ui.ScrollView().Key("c-sr-list").TrackScroll(s.consoleScrollState("subrail-list")).Style(style.Grow(1), style.MinHeight(0)).Children(func() {
				ui.Column().Style(style.Gap(2)).Children(func() {
					sectionsAbove := false
					if s.renderSubrailBotsAndGroupsSection(q) {
						sectionsAbove = true
					}
					if q != "" && !mainMatches && len(filteredWBs) == 0 && len(filteredSides) == 0 {
						ui.Column().Key("c-sr-empty").Style(
							style.Padding(20, 12), style.Radius(14), style.Gap(8),
							style.Align(style.Center), style.Background(theme.SurfaceLow),
						).Children(func() {
							ui.Icon(iconSearch).Style(style.FontSize(16), style.TextColor(theme.Ink3))
							ui.Text(fmt.Sprintf(s.tr("未找到匹配「%s」的会话", "No threads matching %q"), strings.TrimSpace(rawQ))).Style(
								style.FontSize(12.5), style.TextColor(theme.Ink2),
							)
							ui.Box().Key("c-sr-empty-clear").Style(
								style.Padding(4, 10), style.Radius(999), style.Background(theme.SecContainer),
								style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(s.tr("清除搜索条件", "Reset search")).Children(func() {
								ui.Text(s.tr("清除搜索条件", "Reset search")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.OnSecContainer))
							}).OnClick(func() {
								s.setStr("console:search", &s.console.searchInput, "")
								s.invalidate()
							})
						})
						return
					}

					for i, ent := range entries {
						if ent.isWBGroup {
							// One hairline above and one below the whole block. Directly
							// under the top divider the upper one would be a double line.
							if i > 0 || sectionsAbove {
								subrailHairline("c-wb-line-top")
							}
							// Quiet collapsible "工作台" tab: plain icon + regular weight text,
							// zero bold, zero highlight, zero pinning — blends with side chats.
							toggleWB := func() {
								s.console.wbExpanded = !s.console.wbExpanded
								s.invalidate()
							}
							ui.Row().Key("c-wb-hd").Group().Style(
								style.Padding(0, 8, 0, 0), style.Radius(999), style.Gap(4), style.Align(style.Center),
								style.Background(style.Transparent),
								style.Hover(style.Background(theme.SurfaceHigh)),
								style.Cursor(style.CursorPointer),
							).OnClick(toggleWB).Children(func() {
								ui.Row().Key("c-wb-hd-toggle").Style(
									style.Grow(1), style.MinWidth(0), style.Gap(7), style.Align(style.Center),
									style.Padding(7, 4, 7, 11), style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(s.tr("工作台", "Workbench")).Children(func() {
									ui.Icon(lucide.Folder()).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
									ui.Text(s.tr("工作台", "Workbench")).Style(
										style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2),
										style.Grow(1), style.MinWidth(0), style.SingleLine(true),
									)
									if !s.console.wbExpanded && q == "" {
										ids := make([]string, 0, len(filteredWBs))
										for _, wb := range filteredWBs {
											ids = append(ids, wb.ID)
										}
										s.renderCollapsedRunningBadge("c-wb-running", s.runningCountAmong(ids))
									}
									if wbUnread > 0 {
										ui.Box().Key("c-wb-unread").Style(
											style.Padding(1, 6), style.Radius(999),
											style.Background(accent.Container), style.NoShrink(true),
										).Children(func() {
											ui.Text(fmt.Sprint(wbUnread)).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer))
										})
									}
								}).OnClick(toggleWB)

								// The only way to create a workbench, so it is faintly
								// visible at rest.
								ui.Box().Key("c-wb-new").Style(
									style.Width(20), style.Height(20), style.Radius(999),
									style.Opacity(0.7), style.GroupHover(style.Opacity(1)),
									style.Hover(style.Opacity(1), style.Background(theme.SurfaceContainer)),
									style.Cursor(style.CursorPointer), style.NoShrink(true),
								).Role(ui.RoleButton).Label(s.tr("新建工作台会话", "New Workbench Session")).Tooltip(s.tr("新工作台", "New Workbench")).Children(func() {
									ui.Icon(iconPlus).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
								}).OnClick(func() {
									s.openNewWorkbenchModal("")
								})

								chev := iconNext
								if s.console.wbExpanded || q != "" {
									chev = lucide.ChevronDown()
								}
								ui.Box().Key("c-wb-chev").Style(
									style.Width(18), style.Height(18), style.Radius(999),
									style.Cursor(style.CursorPointer), style.NoShrink(true),
								).Children(func() {
									ui.Icon(chev).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
								}).OnClick(toggleWB)
							})

							if (s.console.wbExpanded || q != "") && len(filteredWBs) > 0 {
								s.renderWorkbenchList(filteredWBs, q)
							}
							subrailHairline("c-wb-line-bottom")
							continue
						}

						side := ent.side
						active := s.sess.activeID == side.ID
						bg, fg := style.Transparent, theme.Ink2
						if active {
							bg, fg = theme.SecContainer, theme.OnSecContainer
						}
						openSide := func() {
							s.switchSession(side.ID)
							s.consoleSwitchView(cViewChat)
						}
						sideShared := len(normalizedMounts(&side)) > 0
						sideSlot := s.registerQuickSidebarTarget(side.ID)
						sideRow := ui.Row().Key("c-side-"+side.ID).Group().Style(
							style.Padding(0, 8, 0, 0), style.Radius(999), style.Gap(3), style.Align(style.Center),
							style.Background(bg), style.Hover(style.Background(func() style.Color {
								if active {
									return bg
								}
								return theme.SurfaceHigh
							}())),
							style.Cursor(style.CursorPointer),
							staggeredSidebarRowMotion(0),
						).OnClick(openSide)
						s.attachSidebarLamp("sr:side:"+side.ID, 999, sideRow)
						sideRow.Children(func() {
							ui.Row().Key("c-side-open-"+side.ID).Style(
								style.Grow(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center),
								style.Padding(7, 4, 7, 11), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(side.Title).Children(func() {
								ui.Text(side.Title).Style(
									style.FontSize(12.5), style.FontWeight(func() style.Weight {
										if active {
											return 600
										}
										return 500
									}()), style.TextColor(fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
								).TooltipTruncated()
								s.renderSessionBadge(&side)
								s.renderRowLiveDot(side.ID)
								if sideShared {
									ui.Box().Key("c-side-shared-"+side.ID).Style(
										style.Width(6), style.Height(6), style.Radius(3),
										style.Background(sharedDotColor), style.NoShrink(true),
									).Tooltip(s.tr("已关联项目空间", "Linked to project"))
								}
								if side.Unread {
									s.attentionPing(side.ID, ui.Box().Key("c-side-unread-"+side.ID).Style(
										style.Padding(1, 6), style.Radius(999),
										style.Background(accent.Container), style.NoShrink(true),
									).Children(func() {
										ui.Text("1").Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer))
									}), theme.Ink2)
								}
							}).OnClick(openSide)

							s.renderHoldCmdBadge(sideSlot)
							sideConfirmKey := "side:" + side.ID
							if !s.isDeleteConfirmArmed(sideConfirmKey) {
								ui.Box().Key("c-side-del-"+side.ID).Style(
									style.Width(20), style.Height(20), style.Radius(999),
									style.Opacity(0), style.GroupHover(style.Opacity(1)),
									style.Hover(style.Opacity(1), style.Background(theme.SurfaceContainer)),
									style.Cursor(style.CursorPointer), style.NoShrink(true),
								).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("删除会话 %s", "Delete chat %s"), side.Title)).Tooltip(s.tr("删除", "Delete")).Children(func() {
									ui.Icon(iconTrash).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
								}).OnClick(func() {
									s.armDeleteConfirm(sideConfirmKey)
								})
							}
						})
						if s.isDeleteConfirmArmed("side:" + side.ID) {
							s.renderSidebarDeleteConfirmBar("c-side-del-"+side.ID, s.worktreeDeleteWarning(side), func() {
								s.console.deleteConfirmKey = ""
								backupPath, err := s.deleteSideChat(side.ID)
								if err != nil {
									s.consoleToast(s.tr("删除会话失败：", "Failed to delete chat: ") + err.Error())
									return
								}
								if backupPath != "" {
									s.consoleToast(fmt.Sprintf(s.tr("已删除会话（未提交改动已备份至 %s）", "Chat deleted (backup saved: %s)"), backupPath))
								} else {
									s.consoleToast(s.tr("已删除会话", "Chat deleted"))
								}
							})
						}
					}
				})
			})
		})
	})
}

// renderSidebarChildTree renders Qoder-style nested independent child sessions
// ("└ <title>") directly underneath parentID with a crisp L-shaped elbow
// connector, live running pulse dot, unread dot, and hover delete.
func (s *Shell) renderSidebarChildTree(parentID string, depth int, q string) {
	if depth > 3 {
		return
	}
	children := s.delegatedChildrenOf(parentID)
	if len(children) == 0 {
		return
	}
	leftPad := float32(10 + (depth-1)*14)
	ui.Column().Key(fmt.Sprintf("c-chtree-%s-%d", parentID, depth)).Style(
		style.Padding(1, 0, 2, leftPad), style.Gap(2), style.NoShrink(true),
	).Children(func() {
		for _, ch := range children {
			ch := ch
			if q != "" && !strings.Contains(strings.ToLower(ch.Title+" "+ch.Preview), q) {
				continue
			}
			// Deleted, its Undo still on offer: out of the tree already.
			if s.gemSessionGone(ch.ID) {
				continue
			}
			active := s.sess.activeID == ch.ID
			running := s.isSessionRunningLocked(ch.ID)
			bg, fg := style.Transparent, theme.Ink2
			if active {
				bg, fg = theme.SecContainer, theme.OnSecContainer
			}
			openChild := func() {
				s.switchSession(ch.ID)
				s.consoleSwitchView(cViewChat)
				if ch.Kind == "workbench" {
					s.wbInvalidateGitCache()
					s.refreshWorkbenchDiff()
				}
			}
			ui.Row().Key("c-child-"+ch.ID).Group().Style(
				style.Padding(0, 6, 0, 4), style.Radius(999), style.Gap(5), style.Align(style.Center),
				style.Background(bg), style.Hover(style.Background(func() style.Color {
					if active {
						return bg
					}
					return theme.SurfaceHigh
				}())),
				style.Cursor(style.CursorPointer),
			).OnClick(openChild).Children(func() {
				// Crisp Qoder-style L-elbow connector ("└")
				ui.Box().Key("c-child-elbow-"+ch.ID).Style(
					style.Width(10), style.Height(14), style.Margin(0, 0, 5, 2), style.NoShrink(true),
					style.BorderWidth(0, 0, 1.2, 1.2),
					style.BorderColor(theme.Outline), style.Radius(0, 0, 0, 4),
				)
				ui.Row().Key("c-child-open-"+ch.ID).Style(
					style.Grow(1), style.MinWidth(0), style.Gap(5), style.Align(style.Center),
					style.Padding(5, 4, 5, 0), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(ch.Title).Children(func() {
					ui.Text(ch.Title).Style(
						style.FontSize(12.5), style.FontWeight(func() style.Weight {
							if active {
								return 600
							}
							return 500
						}()), style.TextColor(fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
					)
					if running {
						s.renderRowLiveDot(ch.ID)
					} else if ch.Unread {
						ui.Box().Key("c-child-unread-"+ch.ID).Style(
							style.Width(6), style.Height(6), style.Radius(3),
							style.Background(theme.Mint), style.NoShrink(true),
						).Tooltip(s.tr("子会话已完成", "Child session completed"))
					}
				}).OnClick(openChild)

				childConfirmKey := "child:" + ch.ID
				if !s.isDeleteConfirmArmed(childConfirmKey) {
					ui.Box().Key("c-child-del-"+ch.ID).Style(
						style.Width(20), style.Height(20), style.Radius(999),
						style.Opacity(0), style.GroupHover(style.Opacity(1)),
						style.Hover(style.Opacity(1), style.Background(theme.SurfaceContainer)),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("删除子会话 %s", "Delete child session %s"), ch.Title)).Tooltip(s.tr("删除此子会话", "Delete child session")).Children(func() {
						ui.Icon(iconTrash).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
					}).OnClick(func() {
						s.armDeleteConfirm(childConfirmKey)
					})
				}
			})
			if s.isDeleteConfirmArmed("child:" + ch.ID) {
				s.renderSidebarDeleteConfirmBar("c-child-del-"+ch.ID, s.worktreeDeleteWarning(ch), func() {
					s.console.deleteConfirmKey = ""
					var backupPath string
					var err error
					if ch.Kind == "workbench" {
						backupPath, err = s.deleteWorkbenchSession(ch.ID)
					} else {
						backupPath, err = s.deleteSideChat(ch.ID)
					}
					if err != nil {
						s.consoleToast(s.tr("删除子会话失败：", "Failed to delete child session: ") + err.Error())
						return
					}
					if backupPath != "" {
						s.consoleToast(fmt.Sprintf(s.tr("已删除子会话（未提交改动已备份至 %s）", "Child session deleted (backup saved: %s)"), backupPath))
					} else {
						s.consoleToast(s.tr("已删除子会话", "Child session deleted"))
					}
				})
			}
			s.renderSidebarChildTree(ch.ID, depth+1, q)
		}
	})
}

// ==================== MODE 2: NATIVE IM CHAT VIEW (WIRED TO LIVE PI-GO) ====================

func (s *Shell) consoleSendIM(raw string) {
	s.consoleSendIMWithMode(raw, false)
}

func (s *Shell) consoleSendIMWithMode(raw string, steer bool) {
	txt := strings.TrimSpace(raw)
	hasQuote := strings.TrimSpace(s.console.replyQuoteText) != ""
	if txt == "" && !hasQuote && s.chat.attached == "" && !s.hasPendingAttachments() {
		return
	}
	txt = s.consumeDraftQuoteMarkdown(txt)
	if s.chat.attached != "" {
		if txt == "" {
			txt = "Help me with this text"
		}
		txt += ":\n\n" + s.chat.attached
		s.SetDraftAttached(s.DraftSessionID(), "")
	}
	s.console.attachMenuOpen = false
	s.ClearDraft(s.DraftSessionID())
	s.markStreamUserSend()
	if curRec := s.activeSession(); curRec != nil && curRec.Kind == "bot_group" {
		s.sendBotGroupUserMessage(curRec, txt)
		return
	}
	if !steer && s.handleBotNewPartCommand(s.activeSession(), txt) {
		return
	}
	if !steer && !s.isWorkbenchSessionActive() && !s.hasPendingAttachments() && s.tryHandleConsoleSettingNL(txt) {
		return
	}
	if steer {
		s.sendSteer(txt, "console")
		s.markLatestUserMsgShimmer()
		return
	}
	s.send(txt, "console")
	s.maybeAsyncAutoTitleSession(s.activeSessID(), txt)
	s.markLatestUserMsgShimmer()
}

func (s *Shell) consoleInsertMention(ref, toast string) {
	cur := s.console.inputDraft
	if sig, ok := s.strSigs["console:input"]; ok && sig != nil {
		if live := sig.Peek(); live != "" {
			cur = live
		}
	}
	if cur != "" && !strings.HasSuffix(cur, " ") && !strings.HasSuffix(cur, "\n") {
		cur += " "
	}
	cur += ref + " "
	s.setConsoleDraft(cur)
	s.console.attachMenuOpen = false
	s.consoleToast(toast)
}

// consoleComposerMetaStripEnhanced renders Quiet M3E pills above the Mode 3
// composer (queued indicator, Side Task quotes, and rich AppShot image badges
// showing dimensions / payload size and text-model fallback hints).
func (s *Shell) consoleComposerMetaStripEnhanced() {
	hasQueue := s.chat.running && s.chat.queuedCount > 0
	hasAnns := len(s.chat.sideTaskAnnotations) > 0
	hasImgs := len(s.chat.pendingImages) > 0
	hasFiles := len(s.chat.pendingFiles) > 0
	if !hasQueue && !hasAnns && !hasImgs && !hasFiles {
		return
	}
	accent := s.consoleAccent()
	rec := s.activeSession()
	activeModel, _ := s.wbEffectiveModelThinking(rec)
	textOnlyModel := strings.Contains(strings.ToLower(activeModel), "pro")

	ui.Row().Key("c-comp-meta-strip").KeepFocus().Role(ui.RoleScroll).Label(s.tr("待发送附件", "Pending attachments")).Style(
		style.MaxHeight(96), style.Overflow(style.Scroll), style.NoShrink(true), style.Width(style.Fill),
		style.Gap(6), style.Wrap(true), style.Align(style.Center), style.Padding(0, 2),
	).Children(func() {
		if hasQueue {
			qLbl := s.tr("已排队等待本轮结束", "Queued for next turn")
			if s.chat.queuedCount > 1 {
				qLbl = fmt.Sprintf(s.tr("已排队 %d 条等待本轮结束", "%d queued for next turn"), s.chat.queuedCount)
			}
			ui.Row().Key("c-queue-badge").Style(
				style.Padding(3, 9), style.Radius(999), style.Gap(5), style.Align(style.Center),
				style.Background(theme.SurfaceLow),
			).Children(func() {
				ui.Icon(lucide.Clock()).Style(style.FontSize(11), style.TextColor(accent.Primary), style.NoShrink(true))
				ui.Text(qLbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
			})
		}

		for idx, ann := range s.chat.sideTaskAnnotations {
			idx, ann := idx, ann
			ui.Row().Key("c-st-ann-"+ann.ID).Style(
				style.Padding(3, 8, 3, 6), style.Radius(10), style.Gap(5), style.Align(style.Center),
				style.Background(accent.Container), style.MaxWidth(280),
			).Children(func() {
				ui.Box().Style(style.Padding(0, 5), style.Radius(999), style.Background(accent.Primary), style.NoShrink(true)).Children(func() {
					ui.Text(fmt.Sprintf("#%d", idx+1)).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(accent.OnPrimary))
				})
				ui.Text(ann.Title+" · "+consoleExcerpt(ann.Excerpt, 28)).Style(
					style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer),
					style.SingleLine(true), style.Grow(1), style.MinWidth(0),
				)
				ui.Box().Key("c-st-ann-rm-"+ann.ID).Style(
					style.Width(16), style.Height(16), style.Radius(8),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("移除引用 #%d", "Remove quote #%d"), idx+1)).Children(func() {
					ui.Icon(iconClose).Style(style.FontSize(10), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					if idx >= 0 && idx < len(s.chat.sideTaskAnnotations) {
						s.chat.sideTaskAnnotations = slices.Delete(s.chat.sideTaskAnnotations, idx, idx+1)
						s.invalidate()
					}
				})
			})
		}

		for idx, img := range s.chat.pendingImages {
			idx, img := idx, img
			lbl := strings.TrimSpace(img.Label)
			if lbl == "" {
				lbl = fmt.Sprintf("Image #%d", idx+1)
			}
			tip := lbl
			if img.FilePath != "" {
				tip = img.FilePath
			}
			if textOnlyModel {
				tip += s.tr(" · 当前模型为文本模式，发送时将自动附带上下文/路径", " · Text-only model: context/path metadata will be included")
			}
			ui.Row().Key(fmt.Sprintf("c-pimg-%d", idx)).Style(
				style.MaxWidth(style.Percent(100)),
				style.Padding(3, 8), style.Radius(10), style.Gap(5), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Tooltip(tip).Children(func() {
				s.composerThumb(img)
				ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(500), style.MaxWidth(180), style.MinWidth(0), style.TextColor(theme.Ink), style.SingleLine(true))
				if textOnlyModel {
					ui.Box().Style(style.Padding(1, 5), style.Radius(6), style.Background(theme.WaitBg), style.NoShrink(true)).Children(func() {
						ui.Text(s.tr("窗口摘要", "AX Summary")).Style(style.FontSize(9.5), style.FontWeight(500), style.TextColor(theme.WaitFg), style.SingleLine(true))
					})
				}
				ui.Box().Key(fmt.Sprintf("c-pimg-rm-%d", idx)).Style(
					style.Width(16), style.Height(16), style.Radius(8),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("移除图片 ", "Remove image ") + lbl).Children(func() {
					ui.Icon(iconClose).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					if idx >= 0 && idx < len(s.chat.pendingImages) {
						s.chat.pendingImages = slices.Delete(s.chat.pendingImages, idx, idx+1)
						s.syncPendingAttachmentsToDraft()
						s.invalidate()
					}
				})
			})
		}

		for idx, fp := range s.chat.pendingFiles {
			idx, fp := idx, fp
			name := filepath.Base(fp)
			ico := lucide.FileText()
			meta := ""
			if info, err := os.Stat(fp); err == nil {
				if info.IsDir() {
					ico = lucide.Folder()
					meta = s.tr("目录", "Dir")
				} else {
					meta = humanFileSizeCompact(info.Size())
				}
			}
			ui.Row().Key(fmt.Sprintf("c-pfile-%d", idx)).Style(
				style.Padding(3, 8), style.Radius(10), style.Gap(5), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.MaxWidth(300),
			).Tooltip(fp).Children(func() {
				ui.Icon(ico).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.NoShrink(true))
				ui.Text(name).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true), style.MinWidth(0))
				if meta != "" {
					ui.Box().Style(style.Padding(1, 5), style.Radius(6), style.Background(theme.SurfaceLow), style.NoShrink(true)).Children(func() {
						ui.Text(meta).Style(style.Font(mono), style.FontSize(10), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
				}
				ui.Box().Key(fmt.Sprintf("c-pfile-rm-%d", idx)).Style(
					style.Width(16), style.Height(16), style.Radius(8),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("移除文件 ", "Remove file ") + name).Children(func() {
					ui.Icon(iconClose).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					if idx >= 0 && idx < len(s.chat.pendingFiles) {
						s.chat.pendingFiles = slices.Delete(s.chat.pendingFiles, idx, idx+1)
						s.syncPendingAttachmentsToDraft()
						s.invalidate()
					}
				})
			})
		}
	})
}

// The composer and a reflowing timeline can both move the bottom edge.
// Track this separately from the scroll observer's last user position.
type scrollFollowTarget float32

func (prev *scrollFollowTarget) update(contentH, viewportH float32) (float32, bool) {
	nextMaxY := max(float32(0), contentH-viewportH)
	delta := nextMaxY - float32(*prev)
	*prev = scrollFollowTarget(nextMaxY)
	return nextMaxY, delta > 0.5 || delta < -0.5
}

func (s *Shell) consoleChatContextPill() {
	s.RenderUnifiedContextPill("c-chat-ctx-pill", true)
}

func (s *Shell) consoleChatView(inSig *ui.Signal[string], focusSig *ui.Signal[bool]) {
	s.detachedConversation(false, func() { s.consoleChatCenter(inSig, focusSig) })
}

func (s *Shell) consoleChatCenter(inSig *ui.Signal[string], focusSig *ui.Signal[bool]) {
	accent := s.consoleAccent()
	ia := iaExt(s)
	activeRec := s.activeSession()
	mounts := normalizedMounts(activeRec)

	ui.Row().Key("c-chat-split").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLowest)).Children(func() {
		// Left: IM Main Chat Column (inherits white SurfaceLowest content pane)
		chat := ui.Column().Key("c-chat-col").Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(theme.SurfaceLowest), style.Position(style.Relative))
		chatSize := chat.Size()
		narrow := ui.NewMemo(func() bool {
			w := chatSize.Get().Width
			if w > 0 {
				s.console.lastChatW = w
			} else {
				w = s.console.lastChatW
			}
			return w > 0 && w < 500
		})
		chat.Children(func() {
			// Outside-click dismissal scrim inside IM Chat column for Model & Attach popovers
			if (ia.modelPopOpen && ia.modelPopAnchor == "chat") || s.permPopOpen(permAtChat) || s.console.attachMenuOpen {
				ui.Box().Key("c-chat-pop-scrim").Style(
					style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
					style.Background(style.Transparent), style.ZIndex(24),
				).OnClick(func() {
					s.closeConsolePopovers()
					s.invalidate()
				})
			}

			// Compact Chat Header Bar with clickable Model/Thinking capsule (zero jump needed)
			ui.Box().Key("c-chat-hdr-wrap").Style(style.Width(style.Fill), style.Position(style.Relative), style.ZIndex(25), style.NoShrink(true)).Children(func() {
				ui.Row().Key("c-chat-hdr").Style(
					style.Height(42), style.Padding(0, 20), style.Gap(10), style.Align(style.Center),
					style.When(narrow.Get, style.Padding(0, 12), style.Gap(5)), style.Background(theme.SurfaceLowest),
				).Children(func() {
					chatTitle := s.tr("主聊天 · 个人助理", "Main Chat · Assistant")
					if !s.isMainSession() && activeRec != nil && strings.TrimSpace(activeRec.Title) != "" {
						chatTitle = activeRec.Title
					}
					if activeRec != nil && activeRec.RelationKind == "delegated" && activeRec.ParentID != "" {
						parentName := s.tr("主聊天", "Main Chat")
						if p := s.sessionByID(activeRec.ParentID); p != nil && strings.TrimSpace(p.Title) != "" {
							parentName = p.Title
						}
						parentID := activeRec.ParentID
						ui.Row().Key("c-chat-parent-crumb").Style(
							style.Height(24), style.Padding(0, 8), style.Radius(999), style.Gap(4), style.Align(style.Center),
							style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
							style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(s.tr("返回父会话", "Back to parent")).Tooltip(s.tr("返回父会话：", "Return to parent: ") + parentName).Children(func() {
							ui.Icon(lucide.CornerUpLeft()).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
							ui.Text(oneLine(parentName, 16)).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
						}).OnClick(func() {
							s.switchSession(parentID)
							s.consoleSwitchView(cViewChat)
						})
						s.consolePill(s.tr("独立子会话", "Child Session"), accent.Container, accent.OnContainer)
					}
					if activeRec != nil && activeRec.Kind == "bot" && activeRec.BotID != "" {
						b := s.botProfileOrStub(activeRec.BotID)
						s.mascotAvatar(b, 24, s.botMotion(b))
					}
					ui.Text(chatTitle).Tooltip(chatTitle).Style(style.MinWidth(0), style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					if s.isCloudSession(activeRec) {
						s.renderCloudRunnerBadge("c-chat-hdr-cloud")
					}
					if activeRec != nil && activeRec.ID != mainSessionID {
						if ownerProj, hasOwner := s.workbenchOwnerProject(activeRec); hasOwner {
							retLbl := s.tr("← 回到项目", "← Back to Project")
							ui.Row().Key("c-chat-back-proj-"+ownerProj.ID).Style(
								style.Height(24), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
								style.Background(theme.SurfaceLow), style.Hover(style.Background(theme.SurfaceHigh)),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(retLbl).Tooltip(fmt.Sprintf(s.tr("回到项目「%s」", "Back to project %q"), ownerProj.Title)).Children(func() {
								ui.Text(retLbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary), style.SingleLine(true))
							}).OnClick(func() {
								s.console.activeProjectID = ownerProj.ID
								s.console.projectDetailTab = ""
								s.consoleSwitchView(cViewProjectDetail)
							})
						}
					}
					s.snapshotLineageChip("c-chat-lineage", activeRec)
					s.RenderUnifiedModelCapsule("chat")
					s.permissionChip(permAtChat, s.activeSessID(), narrow.Get)
					s.renderBotHeaderCapsules(activeRec)
					ui.Spacer()
					ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
						s.shareSnapshotAction("c-chat-share-snap", activeRec)
						if s.sessionHasUserTurn(s.activeSessID()) {
							iconBtn("c-chat-trace-btn", s.tr("导出当前会话脱敏诊断 Trace（自动抹除密钥）", "Export sanitized diagnostic trace (secrets scrubbed)"), lucide.FileCode(), iconStyle{
								size: 28, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 14,
							}).OnClick(func() {
								s.exportActiveSessionTraceFromUI()
							})
						}
						s.RenderUnifiedContextPill("c-chat-ctx-pill", true)
						drawerOn := s.console.rightDrawerOpen || s.console.sideTaskPaneOpen
						iconBtn("c-rdrawer-btn", s.tr("打开 / 收起右侧面板", "Toggle Right Drawer"), lucide.PanelRight(), iconStyle{
							size: 28, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 14,
							on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: drawerOn,
						}).OnClick(func() {
							next := !drawerOn
							s.console.rightDrawerOpen = next
							if !next {
								s.console.sideTaskPaneOpen = false
							}
							s.invalidate()
						})
					})
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
				if ia.modelPopOpen && ia.modelPopAnchor == "chat" {
					ui.Box().Key("c-chat-mpop-pos").Role(ui.RoleGroup).Label(s.tr("模型选择", "Model selection")).Style(
						style.Position(style.Absolute), style.Top(44), style.Left(func() float32 { return min(140, max(6, chatSize.Get().Width-348)) }), style.ZIndex(50),
					).Children(func() {
						s.consoleModelPopover(cViewChat)
					})
				}
				if s.permPopOpen(permAtChat) {
					s.permissionPopover(permAtChat, s.activeSessID(), style.Of(
						style.Position(style.Absolute), style.Top(44), style.Width(300), style.ZIndex(50),
						style.Left(func() float32 { return min(220, max(6, chatSize.Get().Width-308)) }),
					))
				}
			})

			// Saved / Linked Project strip when active session has mounted projects
			if len(mounts) > 0 {
				ui.Row().Key("c-linked-strip").Style(
					style.Padding(8, 24), style.Gap(8), style.Align(style.Center),
					style.Background(theme.SurfaceLow), style.NoShrink(true),
				).Children(func() {
					ui.Text(s.tr("✓ 已关联项目", "✓ Linked Projects")).Style(
						style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary), style.NoShrink(true),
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
								style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
								style.Hover(style.Background(theme.SurfaceHigh)),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(label).Children(func() {
								ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(accent.Primary))
								ui.Text(label).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
							}).OnClick(func() {
								s.console.activeProjectID = pid
								s.consoleSwitchView(cViewProjectDetail)
							})
						}
					})
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
			}

			// Conversation scroll area with persistent ScrollState + zero-frame
			// scroll-reset immunity so ui.Dynamic rebuilds (firstVisible token,
			// TurnDone, inline card tab clicks) NEVER flash y=0 or falsely clear
			// stickToBottom.
			stAnim := streamExt(s)
			if stAnim.imScrollState == nil {
				stAnim.imScrollState = ui.NewScrollState()
			}
			springCtrl := s.ensureConsoleSpringScroll()
			sessSwitched := false
			if stAnim.imScrollSessID != s.sess.activeID {
				stAnim.imScrollSessID = s.sess.activeID
				stAnim.lastMsgCount = 0
				stAnim.lastScrollMaxY = 0
				stAnim.savedScrollY = 0
				stAnim.lastObservedY = 0
				stAnim.stickToBottom = true
				stAnim.forceScroll = false
				sessSwitched = true
				springCtrl.Reset(0)
			}
			stAnim.restoringScroll = true
			if sessSwitched || stAnim.stickToBottom || stAnim.forceScroll {
				stAnim.imScrollState.ScrollTo(0, math.MaxFloat32)
			} else {
				stAnim.imScrollState.ScrollTo(0, stAnim.savedScrollY)
			}
			maskSolid := style.RGB(0, 0, 0)
			chatStage := ui.Box().Key("c-chat-scroll-stage").Style(
				style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.Position(style.Relative),
			)
			springMount := springCtrl.BeginMount(s.imSpringScrollEnabled())
			var chatSV ui.Element
			var chatInner ui.Element
			chatStage.Children(func() {
				chatSV = ui.ScrollView().Key("c-chat-scroll").TrackScroll(stAnim.imScrollState).Style(style.Width(style.Fill), style.Height(style.Fill)).Mask(ui.Mask{
					Image: ui.LinearGradient{
						Angle: 180,
						Stops: []ui.GradientStop{
							{At: 0.00, Color: style.Transparent},
							{At: 0.025, Color: maskSolid},
							{At: 0.96, Color: maskSolid},
							{At: 1.00, Color: style.Transparent},
						},
					},
				})
				s.bindInlineWidgetScrollViewport(chatSV, stAnim.imScrollState)
				chatSV.Children(func() {
					chatInner = ui.Column().Style(
						style.MaxWidth(760), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
						style.Padding(20, 28, 36, 28), style.When(narrow.Get, style.Padding(16, 12, 28, 12)), style.Gap(14),
					)
					chatInner.Children(func() {
						s.syncBotIMMotionState()
						botPills := s.sessionBotPills(activeRec)
						s.renderBotChatHeaderPill(activeRec, botPills)
						if activeRec != nil && activeRec.Kind == "bot_group" {
							s.renderBotGroupConversation(activeRec, springMount)
						} else if !s.hasVisibleBotIMMsgs() && !s.botIMShouldShowTyping() && len(botPills) == 0 {
							springCtrl.Reset(0)
							s.consoleChatEmptyHero()
						} else {
							// Quiet centered time divider for active thread
							tsLabel := s.tr("今天", "Today")
							if activeRec != nil && !activeRec.UpdatedAt.IsZero() {
								tsLabel = s.tr("今天", "Today") + " " + activeRec.UpdatedAt.Format("15:04")
							}
							s.consoleTimeDivider("c-time-top", tsLabel)

							// Find last substantive final agent message so only final replies display citation pill
							lastAgentID := 0
							for _, m := range s.chat.msgs {
								if s.botIMMessageVisible(m) && m.role == roleAgent && !m.provisional {
									lastAgentID = m.id
								}
							}
							visMsgs, hiddenBefore, expandMore := s.windowedChatMessages(s.activeSessID(), s.chat.msgs)
							s.renderLoadEarlierMessagesPill("c-chat-load-more", hiddenBefore, expandMore)
							for _, item := range mergeBotPills(visMsgs, botPills, hiddenBefore > 0, s.botIMMessageVisible) {
								if pill := item.pill; pill != nil {
									springMount.WrapRow("c-im-spr-pill-"+pill.key, func() { s.renderBotPill(pill) })
									continue
								}
								m := item.msg
								if !s.botIMMessageVisible(m) {
									if m != nil && m.role == roleAgent {
										s.renderMessageParts(m)
									}
									continue
								}
								springMount.WrapRow(fmt.Sprintf("c-im-spr-%d", m.id), func() {
									s.consoleRenderMessage(m, m.id == lastAgentID)
								})
							}
						}
						s.renderMediaTail()
						s.renderBotIMTypingIndicator(true, "c")
						s.renderTakeoverCard(s.activeSessID())
						s.renderEarlySidecarCard(s.activeSessID())
						s.renderPartialDeliveryCard(s.activeSessID())
					})
				})
				springMount.Attach(chatSV, stAnim.imScrollState, func() bool { return stAnim.restoringScroll }, s.imSpringScrollLive())
				// Reader-owned scroll: the first upward wheel delta releases the follow
				// at once (the event is not consumed: the ScrollView still scrolls).
				chatSV.OnScroll(func(ev ui.ScrollEvent) bool {
					if readerWheelReleases(ev.DY) && stAnim.imScrollState.MaxY() > 0 {
						stAnim.stickToBottom = false
						stAnim.forceScroll = false
						uxGems(s).imUnseen.sync(false, s.chat.msgs)
					}
					return false
				})
				s.renderFloatingScrollPill("c-chat-scroll-pill", stAnim.imScrollState, func() int {
					return uxGems(s).imUnseen.count(s.chat.msgs)
				}, func() {
					stAnim.stickToBottom = true
					stAnim.forceScroll = true
					springCtrl.Reset(peekScrollY(stAnim.imScrollState))
					maxY := max(0, stAnim.imScrollState.MaxY())
					stAnim.imScrollState.ScrollTo(0, maxY, ui.Animation{
						Spring: ui.SpringOptions{Duration: 260 * time.Millisecond, Bounce: 0},
					})
				})
			})
			// Yield auto-scroll ONLY on genuine user upward scroll — never while
			// restoring a freshly mounted ScrollView or on a transient y=0 frame.
			ui.Effect(func() {
				y := stAnim.imScrollState.Y()
				maxY := stAnim.imScrollState.MaxY()
				scrolling := stAnim.imScrollState.Scrolling()
				prevMaxY := stAnim.lastScrollMaxY
				stAnim.lastScrollMaxY = maxY
				if maxY <= 0 {
					stAnim.stickToBottom = true
					stAnim.savedScrollY = 0
					stAnim.lastObservedY = 0
					return
				}
				if stAnim.restoringScroll {
					return
				}
				// Guard against any unprompted y==0 jump right after a ScrollView rebuild
				// while pinned deep down in a scrollable thread.
				if y == 0 && stAnim.lastObservedY > 80 && stAnim.stickToBottom {
					stAnim.imScrollState.ScrollTo(0, maxY)
					return
				}
				if !stAnim.forceScroll && !scrolling && maxY <= prevMaxY+1 {
					dist := maxY - y
					// Scrollbar drags and keys release as the wheel does; the follow
					// comes back only at the very end, once the wheel has let go.
					if y < stAnim.lastObservedY-4 && dist > 56 {
						stAnim.stickToBottom = false
					} else if readerAtEnd(y, maxY) {
						stAnim.stickToBottom = true
					}
					_ = dist
				}
				uxGems(s).imUnseen.sync(stAnim.stickToBottom, s.chat.msgs)
				stAnim.savedScrollY = y
				stAnim.lastObservedY = y
			})
			chatSVSz := chatSV.Size()
			chatInSz := chatInner.Size()
			chatMsgSig := len(s.chat.msgs)
			var followTarget scrollFollowTarget
			ui.Effect(func() {
				sh := chatSVSz.Get().Height
				ih := chatInSz.Get().Height
				if sh <= 0 {
					return
				}
				targetBottom, targetChanged := followTarget.update(ih, sh)
				if ih <= sh {
					stAnim.lastMsgCount = chatMsgSig
					stAnim.forceScroll = false
					stAnim.restoringScroll = false
					stAnim.savedScrollY = 0
					stAnim.lastObservedY = 0
					springCtrl.Reset(0)
					return
				}
				if stAnim.restoringScroll {
					restoreY := targetBottom
					if !stAnim.stickToBottom && !stAnim.forceScroll {
						restoreY = min(stAnim.savedScrollY, targetBottom)
					}
					stAnim.imScrollState.ScrollTo(0, restoreY)
					stAnim.lastMsgCount = chatMsgSig
					stAnim.savedScrollY = restoreY
					stAnim.lastObservedY = restoreY
					stAnim.lastScrollMaxY = targetBottom
					stAnim.forceScroll = false
					stAnim.restoringScroll = false
					springCtrl.Reset(float64(restoreY))
					return
				}
				newMsg := chatMsgSig > stAnim.lastMsgCount
				forced := stAnim.forceScroll
				if targetChanged || newMsg || forced {
					stAnim.lastMsgCount = chatMsgSig
					stAnim.forceScroll = false
					if !stAnim.stickToBottom && !forced {
						return
					}
					if forced {
						springCtrl.Reset(peekScrollY(stAnim.imScrollState))
					}
					if s.panel == nil {
						stAnim.imScrollState.ScrollTo(0, targetBottom)
						stAnim.savedScrollY = targetBottom
						stAnim.lastObservedY = targetBottom
						springCtrl.Reset(float64(targetBottom))
						return
					}
					// Velocity-preserving critically-damped 120Hz spring scroll glide:
					// 300ms for new message launch, 240ms for continuous streaming follow.
					dur := 240 * time.Millisecond
					if newMsg || forced {
						dur = 300 * time.Millisecond
					}
					stAnim.imScrollState.ScrollTo(0, targetBottom, ui.Animation{
						Spring: ui.SpringOptions{Duration: dur, Bounce: 0},
					})
				}
			})

			// Floating Quiet M3E Composer (compact single-line capsule, auto-expands on newline)
			compOuterStyle := style.Of(
				style.MaxWidth(760), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
				style.Padding(8, 28, 18, 28), style.When(narrow.Get, style.Padding(8, 12, 14, 12)), style.NoShrink(true),
			)
			if s.console.attachMenuOpen {
				compOuterStyle = style.Of(compOuterStyle, style.Position(style.Relative), style.ZIndex(30))
			}
			ui.Box().Key("c-comp-outer").Style(compOuterStyle).Children(func() {
				ui.Column().Key("c-comp-col").Style(style.Gap(8)).Children(func() {
					// Inline Attach / Mention popover (projects + workspace files)
					if s.console.attachMenuOpen {
						s.consoleAttachPopover()
					}

					// Context-aware suggestions & curved green pointer arrow sit directly
					// underneath the chat scroll area so nothing severs the arrow from the
					// highlighted sentence in the assistant bubble above.
					s.renderConsoleComposerSuggestions(inSig)

					// Where the session lives (only while a team server is connected)
					s.renderScopePill()
					s.renderInterruptedTurnBar()

					// Pending AppShot images, Side Task quote pills & queued status badge
					s.consoleComposerMetaStripEnhanced()
					s.renderComposerCommentPill()

					// Attached clipboard/reference snippet (carried seamlessly from L2 Chat)
					if s.chat.attached != "" {
						ui.Row().Key("c-attached-bar").KeepFocus().Style(
							style.Padding(7, 10, 7, 12), style.Radius(12), style.Gap(8), style.Align(style.Center),
							style.Background(theme.SurfaceLow),
						).Children(func() {
							ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(theme.Mint), style.NoShrink(true))
							ui.Text(apps.Shorten(strings.Join(strings.Fields(s.chat.attached), " "), 72)).Style(
								style.FontSize(12.5), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
							)
							ui.Box().Key("c-attached-clear").Style(
								style.Width(20), style.Height(20), style.Radius(999),
								style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(s.tr("移除附件文本", "Remove attached text")).Children(func() {
								ui.Icon(iconClose).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
							}).OnClick(func() {
								s.SetDraftAttached(s.DraftSessionID(), "")
							})
						})
					}

					activeDraftSess := s.consoleDraftSessionID()
					running := streamExt(s).runningSig
					ui.Box().Key("c-comp-frame").Style(style.Width(style.Fill), style.Position(style.Relative)).Children(func() {
						var imTA *ui.TextAreaElement
						ui.Row().Key("c-comp-box").Style(
							style.Padding(7, 9, 7, 12), style.Radius(28), style.Gap(8), style.When(narrow.Get, style.Gap(3), style.Padding(7, 6)),
							style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.Cursor(style.CursorText),
							style.Dynamic(func() style.Attr {
								_ = s.revSig().Get()
								_ = running.Get()
								_ = s.themeSig().Get()
								border := theme.Outline
								if s.chat.running {
									// Dim static focus border while executing so the single-pass orbiting
									// comet ring owns the composer perimeter cleanly on Paper & Dark.
									if theme.IsDark() {
										border = theme.Line
									} else {
										border = theme.Outline.Alpha(0.5)
									}
								} else if focusSig != nil && focusSig.Get() {
									border = accent.Primary
								}
								align := style.Center
								d := inSig.Get()
								if strings.Contains(d, "\n") || len([]rune(d)) > 48 {
									align = style.End
								}
								return style.Of(style.BorderColor(border), style.Align(align))
							}),
							style.Shadow(theme.Elev1),
						).OnClick(func() {
							if imTA != nil {
								imTA.Focus()
							}
						}).Children(func() {
							// Left '+' attach / @mention button
							iconBtn("c-comp-attach", s.tr("引用项目或工作区文件", "Attach project or workspace file"), iconPlus, iconStyle{
								size: 30, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 15,
								on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: s.console.attachMenuOpen,
							}).OnClick(func() {
								next := !s.console.attachMenuOpen
								s.closeConsolePopovers()
								s.console.attachMenuOpen = next
								s.invalidate()
							})

							s.uploadButton("c-comp-upload", 30)

							if strings.TrimSpace(s.console.replyQuoteText) != "" {
								s.renderInlineComposerQuote("c-inline-quote", func() {
									if imTA != nil {
										imTA.Focus()
									}
								})
							}

							var prevSelStart, prevSelEnd int
							hasPrevSel := false
							if s.console.imTA != nil && s.console.imTASess == activeDraftSess {
								prevSelStart, prevSelEnd = s.console.imTA.TextSelection()
								hasPrevSel = true
							}
							restoreIMFocus := s.console.imCompFocused
							s.console.imTAGen++
							imGen := s.console.imTAGen

							// The field keeps one name whatever its placeholder offers.
							imRest := s.tr("直接说想推进的事，Enter 发送，Shift+Enter 换行…", "Ask anything… Enter to send, Shift+Enter for newline")
							if s.chat.running {
								imRest = s.tr("运行中：Enter 排队等待本轮结束，⌘Enter 插话纠偏…", "Running: Enter to queue, ⌘Enter to steer mid-flight…")
							}
							imTA = ui.TextArea(inSig).Lines(1, 4).Placeholder(s.composerPlaceholder(imRest)).OnChange(func() {
								v := inSig.Peek()
								s.console.inputDraft = v
								s.stashConsoleDraft(s.consoleDraftSessionID(), v)
							}).OnPaste(func(text string) bool {
								s.console.imCompFocused = true
								return s.TryPasteComposerAttachmentWithText(text)
							}).OnTextKey(func(k ui.TextKey) bool {
								if k.Key == ui.KeyBackspace && k.Mods == 0 && strings.TrimSpace(s.console.replyQuoteText) != "" {
									atStart := k.Text() == ""
									if !atStart && imTA != nil {
										a, b := imTA.TextSelection()
										atStart = a == 0 && b == 0
									}
									if atStart {
										s.ClearDraftReplyQuote(s.DraftSessionID())
										return true
									}
								}
								if s.composerTabFill(k) {
									return true
								}
								if k.Key == ui.KeyEnter && (k.Mods == 0 || k.Mods == ui.Cmd) {
									txt := strings.TrimSpace(k.Text())
									if txt != "" || strings.TrimSpace(s.console.replyQuoteText) != "" || s.hasPendingAttachments() {
										k.SetText("")
										s.consoleSendIMWithMode(txt, k.Mods == ui.Cmd)
									}
									return true
								}
								return false
							})
							imTA.Label(imRest)
							imTA.Key("console-im-ta-"+activeDraftSess).OnFocus(func(in bool) {
								if !in && s.console.imTAGen != imGen {
									return
								}
								s.console.imCompFocused = in
								if focusSig != nil {
									focusSig.Set(in)
								}
							}).Style(
								style.Grow(1), style.MinWidth(0), style.MinHeight(0), style.FontSize(13), style.LineHeight(1.4),
								style.Background(style.Transparent), style.BorderWidth(0), style.Padding(5, 0),
							)
							s.console.imTA = imTA
							s.console.imTASess = activeDraftSess
							if hasPrevSel {
								imTA.SetTextSelection(prevSelStart, prevSelEnd)
							}
							// A filled-in suggestion, redirected typing or an image paste
							// leaves the caret after the draft.
							if s.gemTakeCaretEnd() {
								n := runeLen(inSig.Peek())
								imTA.SetTextSelection(n, n)
								restoreIMFocus = true
							}
							noIMModalBlocking := !ia.modelPopOpen && !s.console.attachMenuOpen &&
								!s.console.feedOpen && !s.console.newWBOpen && !s.botCreateOpen() &&
								!s.botInspectorOpen() && s.console.renamingSessID == "" &&
								s.console.reviewConfirmID == 0 && !s.explore.open
							if s.focusInput && noIMModalBlocking {
								s.focusInput = false
								s.console.imCompFocused = true
								restoreIMFocus = true
							}
							if restoreIMFocus && noIMModalBlocking {
								imTA.AutoFocus(ui.FocusOptions{PreventScroll: true})
							}

							// Reactive action buttons subscribe to inSig without rebuilding TextArea;
							// the 32x32 primary action circle morphs smoothly in-place (150ms ease-out)
							// between Send and Stop to match Agent Lite's tactile send choreography.
							ui.Row().Key("c-comp-actions").Style(style.Gap(6), style.When(narrow.Get, style.Gap(3)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
								lookDynamic(func() {
									_ = s.revSig().Get()
									draft := inSig.Get()
									if !s.chat.running {
										return
									}
									if strings.TrimSpace(draft) == "" && !s.hasPendingAttachments() {
										return
									}
									ui.Box().Key("c-queue").Style(
										style.Height(28), style.Padding(0, 10), style.Radius(999),
										style.Background(theme.SurfaceContainer), style.Hover(style.Background(theme.SurfaceHigh)),
										style.Cursor(style.CursorPointer), style.NoShrink(true), style.Align(style.Center),
										style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.92})),
										ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: curve(curveOut, 150)}),
									).Role(ui.RoleButton).Label(s.tr("排队", "Queue")).Tooltip(s.tr("Enter · 排队等待本轮结束", "Enter · Queue after current turn")).Children(func() {
										ui.Text(s.tr("排队", "Queue")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink), style.Margin(style.AutoMargin, 0))
									}).OnClick(func() {
										txt := strings.TrimSpace(inSig.Peek())
										if txt == "" {
											txt = strings.TrimSpace(s.console.inputDraft)
										}
										s.consoleSendIMWithMode(txt, false)
									})
									ui.Box().Key("c-steer").Style(
										style.Height(28), style.Padding(0, 10), style.Radius(999),
										style.Background(theme.SecContainer), style.Hover(style.Background(theme.SurfaceHigh)),
										style.Cursor(style.CursorPointer), style.NoShrink(true), style.Align(style.Center),
										style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.92})),
										ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: curve(curveOut, 150)}),
									).Role(ui.RoleButton).Label(s.tr("插话纠偏", "Steer")).Tooltip(s.tr("⌘Enter · 立即插话纠偏当前执行", "⌘Enter · Steer running turn")).Children(func() {
										ui.Text(s.tr("插话纠偏", "Steer")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.Margin(style.AutoMargin, 0))
									}).OnClick(func() {
										txt := strings.TrimSpace(inSig.Peek())
										if txt == "" {
											txt = strings.TrimSpace(s.console.inputDraft)
										}
										s.consoleSendIMWithMode(txt, true)
									})
								})

								ui.Box().Key("c-primary-action").Style(
									style.Width(32), style.Height(32), style.Radius(16), style.NoShrink(true),
									style.Pressed(style.Scale(0.92)),
									style.Dynamic(func() style.Attr {
										_ = s.revSig().Get()
										_ = running.Get()
										_ = s.themeSig().Get()
										draft := inSig.Get()
										if s.chat.running {
											return style.Of(
												style.Background(theme.Ink.Alpha(0.10)),
												style.Hover(style.Background(theme.Ink.Alpha(0.16))),
												style.Cursor(style.CursorPointer),
											)
										}
										emptyDraft := strings.TrimSpace(draft) == "" && strings.TrimSpace(s.console.replyQuoteText) == "" && !s.hasPendingAttachments()
										if emptyDraft {
											return style.Of(
												style.Background(theme.Ink.Alpha(0.08)),
												style.Hover(style.Background(theme.Ink.Alpha(0.08))),
												style.Cursor(style.CursorDefault),
											)
										}
										return style.Of(
											style.Background(accent.Primary),
											style.Hover(style.Background(accent.Primary)),
											style.Cursor(style.CursorPointer),
										)
									}),
									ui.Animate(&ui.Transition{Colors: true, Pose: true, Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}}),
								).Role(ui.RoleButton).Label(func() string {
									_ = s.revSig().Get()
									_ = running.Get()
									if s.chat.running {
										return s.tr("停止", "Stop")
									}
									return s.tr("发送", "Send")
								}).Children(func() {
									ui.Show(func() bool {
										_ = s.revSig().Get()
										_ = running.Get()
										return s.chat.running
									}, func() {
										stopIco := ui.Icon(iconStop).Key("c-ico-stop").Style(
											style.FontSize(11), style.TextColor(theme.TomatoD), style.Margin(style.AutoMargin),
										)
										if s.panel != nil && s.isFreshStreamTurn() {
											stopIco.Style(
												style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.84})),
												ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}}),
											)
										}
									}, func() {
										sendIco := ui.Icon(iconSend).Key("c-ico-send").Style(
											style.FontSize(14), style.Margin(style.AutoMargin),
											style.Dynamic(func() style.Attr {
												_ = s.themeSig().Get()
												fg := accent.OnPrimary
												if strings.TrimSpace(inSig.Get()) == "" && strings.TrimSpace(s.console.replyQuoteText) == "" && !s.hasPendingAttachments() {
													fg = theme.Ink.Alpha(0.38)
												}
												return style.TextColor(fg)
											}),
										)
										if s.panel != nil {
											sendIco.Style(
												style.Enter(style.Opacity(0), style.Pose(style.Transform{Scale: 0.84})),
												ui.Animate(&ui.Transition{Colors: true, Pose: true, Opacity: true, Animation: ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut}}),
											)
										}
									})
								}).OnClick(func() {
									if s.chat.running {
										s.stopActiveTurn()
										return
									}
									// Stop just became Send under the pointer: a click meant
									// for Stop must not send the draft.
									if s.gemSendGuarded() {
										return
									}
									txt := strings.TrimSpace(inSig.Peek())
									if txt == "" {
										txt = strings.TrimSpace(s.console.inputDraft)
									}
									if txt == "" && strings.TrimSpace(s.console.replyQuoteText) == "" && !s.hasPendingAttachments() {
										return
									}
									s.consoleSendIM(txt)
								})
							})
						})
						s.consoleComposerSheen(28)
					})
				})
			})
		})

	})
}

func (s *Shell) consoleTimeDivider(key, label string) {
	ui.Row().Key(key).Style(style.Width(style.Fill), style.Justify(style.Center), style.Padding(4, 0, 2, 0)).Children(func() {
		ui.Text(label).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true))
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
		style.Padding(10, 12), style.Radius(16), style.Gap(8),
		style.Background(theme.SurfaceContainer),
		style.Shadow(theme.PopShadow),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Icon(lucide.AtSign()).Style(style.FontSize(13), style.TextColor(accent.Primary))
			ui.Text(s.tr("快速引用项目或工作区文件", "Insert @project or workspace file")).Style(
				style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1),
			)
			ui.Box().Key("c-attach-close").Style(
				style.Width(20), style.Height(20), style.Radius(999),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("关闭引用菜单", "Close attach menu")).Children(func() {
				ui.Icon(iconClose).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
			}).OnClick(func() {
				s.console.attachMenuOpen = false
				s.invalidate()
			})
		})

		s.renderAttachBotMentions()
		if len(projects) > 0 {
			ui.Text(s.tr("项目空间", "Projects")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				limit := min(5, len(projects))
				for i := 0; i < limit; i++ {
					p := projects[i]
					lbl := "@" + p.Title
					ui.Row().Key("c-att-p-"+p.ID).Style(
						style.Padding(4, 10), style.Radius(10), style.Gap(5), style.Align(style.Center),
						style.Background(theme.SurfaceLowest), style.Hover(style.Background(theme.SurfaceHigh)),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(lbl).Children(func() {
						ui.Icon(lucide.Folder()).Style(style.FontSize(11), style.TextColor(accent.Primary))
						ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
					}).OnClick(func() {
						s.consoleInsertMention("@"+p.ID, fmt.Sprintf(s.tr("已引用项目 %s", "Inserted project %s"), p.Title))
					})
				}
			})
		}

		if len(wsFiles) > 0 {
			ui.Text(s.tr("工作区文件", "Workspace Files")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for i, rel := range wsFiles {
					rel := rel
					base := filepath.Base(rel)
					ui.Row().Key(fmt.Sprintf("c-att-f-%d", i)).Style(
						style.Padding(4, 10), style.Radius(10), style.Gap(5), style.Align(style.Center),
						style.Background(theme.SurfaceLowest), style.Hover(style.Background(theme.SurfaceHigh)),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(base).Children(func() {
						ui.Icon(lucide.FileText()).Style(style.FontSize(11), style.TextColor(theme.Ink2))
						ui.Text(base).Style(style.FontSize(11), style.TextColor(theme.Ink), style.SingleLine(true))
					}).OnClick(func() {
						s.consoleInsertMention("@"+rel, fmt.Sprintf(s.tr("已引用文件 %s", "Inserted file %s"), base))
					})
				}
			})
		}

		if len(projects) == 0 && len(wsFiles) == 0 {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(s.tr("当前工作区暂无可引用项目或文件", "No projects or files available yet")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.Grow(1))
				ui.Box().Key("c-att-files").Style(
					style.Padding(4, 10), style.Radius(999), style.Background(theme.SecContainer),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("前往文件", "Open Files")).Children(func() {
					ui.Text(s.tr("前往文件", "Open Files")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.OnSecContainer))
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
	ui.Column().Key("c-empty").Style(
		style.Padding(42, 16, 20, 16), style.Align(style.Center), style.Gap(10),
	).Children(func() {
		ui.Box().Style(style.Width(48), style.Height(48), style.Radius(14), style.Background(theme.SurfaceLow)).Children(func() {
			ui.Box().Style(style.Margin(style.AutoMargin)).Children(func() {
				theme.Mark(9, false, c.Now())
			})
		})
		ui.Text(s.settings.get().EffectiveAgentName()).Style(
			style.Font(theme.Display), style.FontSize(22), style.FontWeight(600),
			style.LetterSpacing(-0.4), style.TextColor(theme.Ink),
		)
		ui.Text(s.tr("原生 Go 桌面控制台 · 与 Agent Lite 轻浮窗共用同一个 pi-go 引擎与本地记忆", "Native Go Console · Unified pi-go runtime & memory with Agent Lite")).Style(
			style.FontSize(13), style.TextColor(theme.Ink2),
		)
		ui.Row().Style(style.Gap(8), style.Margin(10, 0, 0, 0)).Children(func() {
			chip := func(k, lbl string, fn func()) {
				ui.Box().Key(k).Style(
					style.Padding(7, 14), style.Radius(10),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
				}).OnClick(fn)
			}
			chip("ce-wb", s.tr("进入工作台模式", "Open Workbench"), func() {
				if wbs := s.workbenchSessions(); len(wbs) > 0 {
					s.switchSession(wbs[0].ID)
					s.consoleSwitchView(cViewChat)
				} else {
					s.openNewWorkbenchModal("")
				}
			})
			chip("ce-proj", s.tr("浏览项目空间", "Browse Projects"), func() { s.consoleSwitchView(cViewProjects) })
			chip("ce-files", s.tr("打开文件", "Open Files"), func() { s.consoleSwitchView(cViewFiles) })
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

func (s *Shell) consoleRenderMessage(m *message, showCitations bool) {
	accent := s.consoleAccent()
	switch m.role {
	case roleUser:
		quote, body := splitConsoleUserQuote(m.text)
		maxW := float32(520)
		if s.console.rightDrawerOpen {
			maxW = 420
		}
		ui.Row().Key(fmt.Sprintf("cm-%d", m.id)).Group().Style(style.Width(style.Fill), style.Justify(style.End), style.Align(style.Center), style.Gap(6)).Children(func() {
			// Hover-revealed pure-icon copy button beside user's own bubble.
			ui.Row().Key(fmt.Sprintf("c-usr-copy-%d", m.id)).Style(
				style.Height(26), style.Padding(0, 6), style.Radius(999), style.Align(style.Center),
				style.Background(style.Transparent), style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
				style.Opacity(0), style.GroupHover(style.Opacity(1)), style.Hover(style.Opacity(1)),
				ui.Animate(&ui.Transition{Opacity: true, Animation: curve(curveOut, 150)}),
			).Role(ui.RoleButton).Label(s.tr("复制消息", "Copy message")).Tooltip(s.tr("复制消息", "Copy message")).Children(func() {
				ui.Icon(iconCopy).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			}).OnClick(func() {
				copyStr := body
				if copyStr == "" {
					copyStr = m.text
				}
				s.copyText(copyStr)
				s.consoleToast(s.tr("已复制到剪贴板", "Copied to clipboard"))
			})
			bubbleEl := ui.Column().Key(fmt.Sprintf("c-ubub-%d", m.id)).Style(
				style.MinWidth(0), style.MaxWidth(maxW), style.Padding(10, 16), style.Radius(18, 6, 18, 18), style.Gap(6),
				style.Background(accent.Container), style.Origin(0.92, 0.85), style.Position(style.Relative),
			)
			if s.applyBotIMStickerPose(bubbleEl, m.id, 0.92, 0.85) || s.isBotIMBubbleStickerArmed(m.id) {
				s.markBotIMEnterSeen(m.id)
			} else {
				s.enter(bubbleEl, fmt.Sprintf("c:msg:%d", m.id), style.Transform{Y: 14, Scale: 0.97}, style.Transform{}, ui.Animation{
					Spring: ui.SpringOptions{Duration: 280 * time.Millisecond, Bounce: 0},
				})
			}
			s.attachTextSelectionComment(bubbleEl, s.messageSelection(m))
			bubbleEl.Children(func() {
				if quote != "" {
					ui.Row().Key(fmt.Sprintf("cmq-%d", m.id)).Style(
						style.Padding(5, 8), style.Radius(10), style.Gap(6), style.Align(style.Center),
						style.Background(theme.SurfaceLowest),
					).Children(func() {
						ui.Icon(lucide.Reply()).Style(style.FontSize(11), style.TextColor(accent.Primary), style.NoShrink(true))
						ui.Text(quote).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
					})
				}
				if body != "" {
					ui.Text(body).Style(style.FontSize(13), style.LineHeight(1.65), style.TextColor(accent.OnContainer))
				}
				s.renderMessageParts(m)
				s.renderBotIMStickerFlash(m.id, 18, 6, 18, 18, true)
			})
		})
	case roleAgent:
		citesCount := 0
		if showCitations {
			citesCount = len(s.consoleCollectCitations())
		}
		maxW := float32(600)
		if s.console.rightDrawerOpen {
			maxW = 480
		}
		rowEl := ui.Row().Key(fmt.Sprintf("cm-%d", m.id)).Group().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Start), style.Origin(0.05, 1))
		if s.isBotIMBubbleStickerArmed(m.id) {
			s.markBotIMEnterSeen(m.id)
		} else {
			s.enter(rowEl, fmt.Sprintf("c:msg:%d", m.id), style.Transform{Y: 10, Scale: 0.985}, style.Transform{}, ui.Animation{
				Spring: ui.SpringOptions{Duration: 260 * time.Millisecond, Bounce: 0},
			})
		}
		rowSize := rowEl.Size()
		compact := ui.NewMemo(func() bool { w := rowSize.Get().Width; return w > 0 && w < 490 })
		rowEl.Children(func() {
			// Only the last reply is animated at rest.
			s.chatAgentAvatar(accent, showCitations)
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Start), style.Gap(4)).Children(func() {
				// Auto-sized AI bubble: MD3 SurfaceLow fill only (zero border, zero shadow!)
				ui.Row().Style(style.Gap(6), style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.Align(style.End),
					style.When(compact.Get, style.Direction(style.Vertical), style.Align(style.Start))).Children(func() {
					var streamSigs *msgStreamSigs
					var revealed ui.Reader[bool]
					agentBubbleEl := ui.Column().Key(fmt.Sprintf("c-abub-%d", m.id)).Style(
						style.MinWidth(0), style.MaxWidth(maxW), style.Padding(13, 17),
						style.When(compact.Get, style.MaxWidth(style.Percent(100)), style.Padding(10, 12)), style.Radius(6, 18, 18, 18), style.Gap(10),
						style.Background(theme.SurfaceLow),
						style.Position(style.Relative),
					)
					if s.applyBotIMStickerPose(agentBubbleEl, m.id, 0.08, 0.85) {
						s.markBotIMEnterSeen(m.id)
					}
					s.attachTextSelectionComment(agentBubbleEl, s.messageSelection(m))
					agentBubbleEl.Children(func() {
						opts := *s.imStreamMarkdownOpts()
						opts.ShareSelection = true
						streamSigs, revealed = s.consoleRenderAgentBubbleBodyWithOpts(m, &opts)
						s.renderMessageParts(m)
						if m.settingCard != nil {
							s.consoleInlineSettingCard(m)
						}
						s.renderBotIMStickerFlash(m.id, 6, 18, 18, 18, false)
					})

					renderHoverActs := func() {
						// Hover-revealed pure-icon action bar beside the bubble (transparent, zero heavy gray pills!)
						ui.Row().Key(fmt.Sprintf("c-msg-acts-%d", m.id)).Style(
							style.Gap(2), style.Align(style.Center), style.NoShrink(true),
							style.Opacity(0), style.GroupHover(style.Opacity(1)), style.Hover(style.Opacity(1)),
							ui.Animate(&ui.Transition{Opacity: true, Animation: curve(curveOut, 150)}),
						).Children(func() {
							hoverIcon := func(key, lbl string, ico *ui.SVG, badge string, fn func()) {
								ui.Row().Key(key).Style(
									style.Height(26), style.Padding(0, 6), style.Radius(999), style.Gap(3), style.Align(style.Center),
									style.Background(style.Transparent), style.Hover(style.Background(theme.SurfaceHigh)),
									style.Cursor(style.CursorPointer), style.NoShrink(true),
								).Role(ui.RoleButton).Label(lbl).Tooltip(lbl).Children(func() {
									ui.Icon(ico).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
									if badge != "" {
										ui.Text(badge).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
									}
								}).OnClick(fn)
							}

							hoverIcon(fmt.Sprintf("c-act-reply-%d", m.id), s.tr("引用回复", "Reply"), lucide.Reply(), "", func() {
								s.SetDraftReplyQuote(s.DraftSessionID(), s.settings.get().EffectiveAgentName(), strings.TrimSpace(s.sanitizeMessageTextForCopy(s.activeSessID(), m)), m.id)
								s.focusInput = true
								s.consoleToast(s.tr("已引用该消息，可在输入框直接回复", "Quote attached to composer"))
							})

							hoverIcon(fmt.Sprintf("c-act-copy-%d", m.id), s.tr("复制", "Copy"), iconCopy, "", func() {
								s.copyText(s.sanitizeMessageTextForCopy(s.activeSessID(), m))
								s.consoleToast(s.tr("已复制到剪贴板", "Copied to clipboard"))
							})

							hoverIcon(fmt.Sprintf("c-act-sticker-%d", m.id), s.tr("贴纸穿透", "Pin Sticker"), lucide.Pin(), "", func() {
								body := strings.TrimSpace(s.sanitizeMessageTextForCopy(s.activeSessID(), m))
								if body == "" {
									body = strings.TrimSpace(m.text)
								}
								s.PinReferenceSticker(oneLine(body, 28), body)
							})

							hoverIcon(fmt.Sprintf("c-act-stask-%d", m.id), s.tr("在侧边子会话展开", "Open Side Task"), lucide.Columns2(), "", func() {
								if _, err := s.StartSideTask(s.sess.activeID, consoleExcerpt(m.text, 18)); err != nil {
									s.consoleToast(err.Error())
								}
							})

							if citesCount > 0 {
								citeLbl := fmt.Sprintf(s.tr("引用依据 (%d)", "Citations (%d)"), citesCount)
								badge := fmt.Sprint(citesCount)
								hoverIcon(fmt.Sprintf("c-act-cites-%d", m.id), citeLbl, lucide.BookOpen(), badge, func() {
									s.console.sideTaskPaneOpen = false
									s.console.rightDrawerOpen = true
									s.console.rightDrawerTab = "cites"
									s.console.focusedCiteIdx = 0
									s.invalidate()
								})
							}
						})
					}
					if streamSigs == nil {
						renderHoverActs()
					} else {
						// Hold hover actions until streaming finishes AND final fade-in settles.
						ui.Show(func() bool {
							return streamSigs.done.Get() && (revealed == nil || revealed.Get())
						}, renderHoverActs)
					}
				})
				if m.done && !m.provisional {
					s.RenderInlineSkillSuggestion(s.activeSessID(), m.id)
				}
			})
		})
	case roleCard:
		if m.confirm != nil {
			s.consoleConfirmCard(m)
		} else if m.cardRef != nil {
			s.renderInlineCardRefBubble(m, !s.isWorkbenchSessionActive())
		} else if m.card != nil {
			s.consoleRenderCardMessage(m)
		} else if m.setup != "" {
			ui.Box().Key(fmt.Sprintf("csetup-%d", m.id)).Style(style.Width(style.Fill), style.MaxWidth(640)).Children(func() {
				s.setupCard(m)
			})
		}
	case roleNotice:
		fg := theme.Ink2
		if m.isErr {
			fg = theme.TomatoD
		}
		ui.Row().Key(fmt.Sprintf("cm-%d", m.id)).Style(style.Align(style.Center), style.Gap(10), style.Padding(6, 12), style.Radius(10), style.Background(theme.SurfaceLow)).Children(func() {
			if m.action != nil {
				btnEl(m.actionL, btnPrimary, true).Key("notice-act").Style(style.NoShrink(true)).OnClick(m.action)
			}
			ui.Text(m.text).Key("notice-text").Style(style.FontSize(12.5), style.TextColor(fg), style.Shrink(1), style.MinWidth(0))
		})
	}
}

// ==================== SLOT: chat.actionCard (CONFIRM + 2-STEP REVIEW + A2A) ====================

func (s *Shell) consoleConfirmCard(m *message) {
	cf := m.confirm
	accent := s.consoleAccent()
	xray := s.isConsoleXray()

	borderCol := theme.Outline
	borderW := float32(1)
	borderSty := style.Solid
	if xray {
		borderCol = accent.Primary
		borderW = 1.5
		borderSty = style.Dashed
	}

	// Resolved confirm cards collapse cleanly into a compact 1-line receipt pill
	// so history never stacks giant white approval cards across the chat stream.
	if cf.state != confirmPending {
		statusTxt := s.tr("✓ 已允许执行", "✓ Approved")
		statusFg := accent.Primary
		switch cf.state {
		case confirmNo:
			statusTxt = s.tr("× 已暂不执行", "× Skipped")
			statusFg = theme.Ink3
		case confirmExpired:
			statusTxt = s.tr("× 已超时未确认", "× Expired")
			statusFg = theme.Ink3
		}
		ui.Row().Key(fmt.Sprintf("ccf-%d", m.id)).Style(
			style.Padding(6, 12), style.Radius(999), style.Gap(8), style.Align(style.Center),
			style.Background(theme.SurfaceLow), style.AlignSelf(style.Start),
		).Children(func() {
			ui.Text(statusTxt).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(statusFg), style.NoShrink(true))
			ui.Text("·").Style(style.FontSize(11), style.TextColor(theme.Ink3))
			ui.Text(consoleExcerpt(cf.req.Title, 48)).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.SingleLine(true))
		})
		return
	}

	if cf.state == confirmPending && s.confirmHasExtendedFeatures(cf) {
		s.renderEnhancedConsoleConfirmCard(m, cf)
		return
	}

	ui.Row().Key(fmt.Sprintf("ccf-%d", m.id)).Style(
		style.Width(style.Fill), style.Padding(12, 14), style.Radius(14), style.Gap(12), style.Align(style.Center),
		style.Background(theme.SurfaceLowest), style.BorderWidth(borderW), style.BorderStyle(borderSty), style.BorderColor(borderCol),
	).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(theme.WaitBg)).Children(func() {
					ui.Text(s.tr("动作确认", "Action Confirm")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.WaitFg))
				})
				if xray {
					ui.Box().Style(style.Padding(2, 7), style.Radius(6), style.Background(accent.Container)).Children(func() {
						ui.Text("Slot: chat.actionCard").Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer))
					})
				}
				ui.Text(cf.req.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
			})
			detail := strings.TrimSpace(cf.req.Detail)
			if detail == "" && len(cf.req.Items) > 0 {
				detail = strings.Join(cf.req.Items, " · ")
			}
			if detail != "" {
				ui.Text(consoleExcerpt(detail, 96)).Style(style.FontSize(12.5), style.TextColor(theme.Ink2), style.SingleLine(true))
			}
		})

		if cf.state == confirmPending {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				ui.Box().Key(fmt.Sprintf("cf-no-%d", m.id)).Style(
					style.Padding(6, 12), style.Radius(999), style.Background(style.Transparent),
					style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("暂不", "Later")).Children(func() {
					ui.Text(s.tr("暂不", "Later")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
				}).OnClick(func() {
					s.answerConfirm(cf, false)
					s.consoleToast(s.tr("已暂不执行该动作", "Action skipped"))
				})

				s.consolePrimaryBtn(fmt.Sprintf("cf-review-%d", m.id), s.tr("审阅并确认", "Review & Approve"), func() {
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
			ui.Text(statusTxt).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(statusFg), style.NoShrink(true))
		}
	})
}

func (s *Shell) consoleA2ACard(it apps.InboxItem) {
	accent := s.consoleAccent()
	xray := s.isConsoleXray()

	borderCol := theme.Outline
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
		style.Background(theme.SurfaceLowest), style.BorderWidth(borderW), style.BorderStyle(borderSty), style.BorderColor(borderCol),
	).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(accent.Container)).Children(func() {
					ui.Text(s.tr("跨人协作 · A2A", "A2A Collab")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer))
				})
				if xray {
					ui.Box().Style(style.Padding(2, 7), style.Radius(6), style.Background(theme.SurfaceLow)).Children(func() {
						ui.Text("chat.actionCard").Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
					})
				}
				ui.Text(sender).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3), style.SingleLine(true))
			})
			ui.Text(it.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
			if it.Body != "" {
				ui.Text(consoleExcerpt(it.Body, 96)).Style(style.FontSize(12.5), style.TextColor(theme.Ink2), style.SingleLine(true))
			}
		})

		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			ui.Box().Key("c-a2a-sum-"+it.ID).Style(
				style.Padding(6, 12), style.Radius(999), style.Background(theme.SecContainer),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(s.tr("仅给摘要", "Summary Only")).Children(func() {
				ui.Text(s.tr("仅给摘要", "Summary Only")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.SingleLine(true))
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
	find := func(msgs []*message) {
		for _, m := range msgs {
			if m != nil && m.id == s.console.reviewConfirmID && m.confirm != nil {
				targetMsg = m
			}
		}
	}
	find(s.chat.msgs)
	// The cockpit shows the cards of sessions other than the open one.
	for _, st := range s.sess.cache {
		if targetMsg == nil && st != nil {
			find(st.msgs)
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
		style.Background(style.RGBA(18, 20, 26, 0.42)), style.ZIndex(55),
		style.Align(style.Center), style.Justify(style.Center),
	).OnClick(closeModal).Children(func() {
		ui.Column().Key("c-review-card").Style(
			style.Width(480), style.MaxWidth(520), style.Padding(22, 24), style.Radius(28), style.Gap(14),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(theme.PopShadow),
		).OnClick(func() {}).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Box().Style(style.Width(28), style.Height(28), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
					ui.Icon(lucide.ShieldCheck()).Style(style.FontSize(14), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(s.tr("动作审阅与二次确认", "Review & Confirm Action")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
					subLbl := s.tr("请核对以下即将执行的操作与命令参数", "Inspect the command and parameters before approving")
					if s.isConsoleXray() {
						subLbl = "Slot: chat.actionCard"
					}
					ui.Text(subLbl).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				})
				iconBtn("c-rev-x", s.tr("关闭审阅弹窗", "Close review modal"), iconClose, iconStyle{
					size: 28, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 14,
				}).OnClick(closeModal)
			})

			ui.Column().Style(
				style.Padding(12, 14), style.Radius(14), style.Gap(8),
				style.Background(theme.SurfaceLow),
			).Children(func() {
				verb := strings.TrimSpace(cf.req.Verb)
				if verb == "" {
					verb = s.tr("执行受控动作", "Execute Action")
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(s.tr("目标操作", "Action")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3), style.NoShrink(true))
					ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(accent.Container)).Children(func() {
						ui.Text(verb).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer))
					})
				})
				ui.Text(cf.req.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
				if strings.TrimSpace(cf.req.Detail) != "" {
					ui.Box().Style(style.Padding(8, 10), style.Radius(10), style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
						ui.Text(cf.req.Detail).Style(style.Font(mono), style.FontSize(11), style.LineHeight(1.5), style.TextColor(theme.Ink))
					})
				}
				if len(cf.req.Items) > 0 {
					ui.Column().Style(style.Gap(4), style.Padding(4, 0, 0, 0)).Children(func() {
						for i, it := range cf.req.Items {
							ui.Text(fmt.Sprintf("• %s", it)).Key(fmt.Sprintf("c-rev-it-%d", i)).Style(
								style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink2),
							)
						}
					})
				}
				if diffs := s.ConfirmDiffItems(cf); len(diffs) > 0 {
					ui.Column().Key("c-rev-diffs").Style(
						style.Padding(8, 10), style.Radius(10), style.Gap(4),
						style.Background(theme.ErrBg), style.BorderWidth(1), style.BorderColor(theme.Tomato.Alpha(0.55)),
					).Children(func() {
						ui.Text(s.tr("⚠ 仅列出本次变更项", "⚠ Changed Items Only")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.TomatoD))
						for i, d := range diffs {
							ui.Text(fmt.Sprintf("• %s: %s → %s", d.Label, d.OldValue, d.NewValue)).Key(fmt.Sprintf("c-rev-d-%d", i)).Style(
								style.Font(mono), style.FontSize(11), style.TextColor(theme.TomatoD),
							)
						}
					})
				}
				if secrets := s.ConfirmSecretFindings(cf); len(secrets) > 0 {
					ui.Column().Key("c-rev-secrets").Style(
						style.Padding(8, 10), style.Radius(10), style.Gap(5),
						style.Background(theme.WaitBg), style.BorderWidth(1), style.BorderColor(theme.WaitFg.Alpha(0.45)),
					).Children(func() {
						ui.Text(fmt.Sprintf(s.tr("🔒 检测到 %d 处敏感字段/密钥", "🔒 %d sensitive secret(s) detected"), len(secrets))).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.TomatoD))
						for i, sf := range secrets {
							ui.Text(fmt.Sprintf("• %s: %s", sf.Label, sf.Masked)).Key(fmt.Sprintf("c-rev-s-%d", i)).Style(
								style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink2),
							)
						}
						if cf.state == confirmPending && !cf.req.ReadOnlyArgs {
							s.consolePrimaryBtn("c-rev-redact", s.tr("一键脱敏并原地重检放行", "Redact & Re-Check to Resume"), func() {
								s.RedactAndRecheckConfirm(cf)
							})
						} else if cf.req.ReadOnlyArgs {
							ui.Text(s.tr("外部代理不支持改写参数，请拒绝执行并在清理敏感信息后重试", "External agent args are read-only; decline and remove secrets before retrying")).Style(style.FontSize(11), style.TextColor(theme.TomatoD))
						}
					})
				}
				if s.confirmHasExtendedFeatures(cf) {
					s.renderConfirmEditableFields("c-rev", cf, s.ensureConfirmMeta(cf))
				}
			})

			ui.Text(s.tr("确认后将立即由本地 Agent Lite 执行并写入执行轨迹。", "Once confirmed, Agent Lite executes this action locally and records an audit entry.")).Style(
				style.FontSize(11), style.TextColor(theme.Ink3),
			)

			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Align(style.Center)).Children(func() {
				ui.Box().Key("c-rev-cancel").Style(
					style.Padding(7, 14), style.Radius(999), style.Background(style.Transparent),
					style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("取消", "Cancel")).Children(func() {
					ui.Text(s.tr("取消", "Cancel")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
				}).OnClick(closeModal)

				ui.Box().Key("c-rev-decline").Style(
					style.Padding(7, 14), style.Radius(999), style.Background(style.Transparent),
					style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("拒绝执行", "Decline")).Children(func() {
					ui.Text(s.tr("拒绝执行", "Decline")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.TomatoD))
				}).OnClick(func() {
					s.answerConfirm(cf, false)
					s.console.reviewConfirmID = 0
					s.consoleToast(s.tr("已拒绝该动作", "Action declined"))
				})

				confirmBtnLbl := s.tr("确认并执行", "Confirm & Execute")
				if s.ConfirmHasEdits(cf) {
					confirmBtnLbl = s.tr("按修改后参数放行", "Approve with Edited Args")
				}
				s.consolePrimaryBtn("c-rev-confirm", confirmBtnLbl, func() {
					s.answerConfirm(cf, true)
					s.console.reviewConfirmID = 0
					s.consoleToast(s.tr("✓ 已确认并允许执行", "✓ Action approved"))
				})
			})
		})
	})
}

// ==================== IM RIGHT DRAWER (IM CHAT ONLY) ====================

type consoleCiteItem struct {
	Title       string
	Subtitle    string
	Excerpt     string
	ProjectID   string
	ProjectName string
	Kind        string // "project_file" | "source" | "wiki" | "project_wiki" | "memory" | "project"
}

func classifyRecallSource(raw string) string {
	t := strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(t, "personal:[["):
		return "wiki"
	case strings.HasPrefix(t, "project:") && strings.Contains(t, "[["):
		return "project_wiki"
	case strings.HasPrefix(t, "(") && strings.Contains(t, ")"):
		return "memory"
	case strings.Contains(t, "/sources/") || strings.HasPrefix(t, "projects/") || strings.Contains(t, "/"):
		return "project_file"
	default:
		return "memory"
	}
}

func classifyReceiptKind(r memory.ContextReceipt) string {
	hasFile, hasProjWiki, hasWiki, hasMemory := false, false, false, false
	for _, src := range r.AutoRecallSources {
		if strings.TrimSpace(src) == "" {
			continue
		}
		switch classifyRecallSource(src) {
		case "project_file":
			hasFile = true
		case "project_wiki":
			hasProjWiki = true
		case "wiki":
			hasWiki = true
		case "memory":
			hasMemory = true
		}
	}
	switch {
	case hasFile:
		return "project_file"
	case hasProjWiki:
		return "project_wiki"
	case hasWiki:
		return "wiki"
	case hasMemory:
		return "memory"
	case len(r.MountedProjects) > 0 || strings.TrimSpace(r.PassiveProjectHit) != "":
		return "project"
	default:
		return ""
	}
}

func sanitizeCiteText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip internal debug tags and raw markdown noise so citations read like clean prose
	for _, tok := range []string{
		"[UNPROMOTED SIDE DRAFT]",
		"[UNPROMOTED]",
		"personal:[[",
		"[[",
		"]]",
		"**",
		"__",
		"`",
	} {
		s = strings.ReplaceAll(s, tok, "")
	}
	return strings.Join(strings.Fields(s), " ")
}

func isTrivialReceiptTitle(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	switch low {
	case "", "hi", "hello", "hey", "你好", "测试", "test", "ping":
		return true
	}
	return false
}

func (s *Shell) consoleCollectCitations() []consoleCiteItem {
	var out []consoleCiteItem
	if s.mem == nil {
		return out
	}
	activeSessID := strings.TrimSpace(s.sess.activeID)
	if activeSessID == "" {
		activeSessID = mainSessionID
	}
	seenTitle := map[string]bool{}

	// 1. Per-session real citations (project files / Wiki / historical memory / mounted projects).
	// Strictly scoped to the active session, and skips turns that only loaded baseline rules.
	for _, r := range s.mem.RecentContextReceipts(30) {
		rSessID := strings.TrimSpace(r.SessionID)
		if rSessID == "" {
			rSessID = mainSessionID
		}
		if rSessID != activeSessID {
			continue
		}
		kind := classifyReceiptKind(r)
		if kind == "" {
			continue
		}
		title := sanitizeCiteText(r.PromptPreview)
		if isTrivialReceiptTitle(title) {
			continue
		}
		if seenTitle[title] {
			continue
		}
		seenTitle[title] = true

		var parts []string
		if len(r.AutoRecallSources) > 0 {
			var cleanSrcs []string
			for _, src := range r.AutoRecallSources {
				if cs := sanitizeCiteText(src); cs != "" {
					cleanSrcs = append(cleanSrcs, cs)
				}
			}
			if len(cleanSrcs) > 0 {
				parts = append(parts, s.tr("来源：", "Sources: ")+strings.Join(cleanSrcs, " · "))
			}
		}
		if len(r.MountedProjects) > 0 {
			parts = append(parts, s.tr("挂载项目：", "Mounted: ")+strings.Join(r.MountedProjects, ", "))
		}
		if r.PassiveProjectHit != "" {
			parts = append(parts, s.tr("命中项目：", "Matched project: ")+r.PassiveProjectHit)
		}
		if len(r.ActiveRules) > 0 {
			parts = append(parts, s.tr("规则：", "Rules: ")+strings.Join(r.ActiveRules, "、"))
		}
		excerpt := consoleExcerpt(strings.Join(parts, " · "), 140)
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
		out = append(out, consoleCiteItem{
			Title:       consoleExcerpt(title, 44),
			Subtitle:    sub,
			Excerpt:     excerpt,
			ProjectID:   pid,
			ProjectName: pname,
			Kind:        kind,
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
				Subtitle:    s.tr("项目文件", "Project File") + " · " + pname,
				Excerpt:     consoleExcerpt(sanitizeCiteText(srcs[k]), 110),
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
	parentID := s.sess.activeID
	if parentID == "" {
		parentID = mainSessionID
	}
	sideTasks := s.sideTasksForParent(parentID)
	hasBTW := len(sideTasks) > 0 || s.console.sideTaskPaneOpen

	tab := s.console.rightDrawerTab
	if s.console.sideTaskPaneOpen && tab == "" {
		tab = "btw"
	}
	if tab == "btw" && !hasBTW {
		tab = "cites"
	}
	if tab == "" {
		tab = "cites"
	}

	sessInbox, sessTodos := s.sessionDrawerTodos(parentID)
	todoBadge := len(sessInbox) + len(sessTodos)

	ui.Column().Key("c-rdrawer").Style(
		style.Width(style.Fill), style.Height(style.Fill),
		style.Background(theme.SurfaceLow), style.NoShrink(true),
	).Children(func() {
		// MD3 Tabs: compact labels (引用 / 成果 / 待办 / 动态 + dynamic 支线 for /btw)
		ui.Row().Key("c-rd-hd").Style(
			style.Padding(8, 10, 0, 10), style.Gap(2), style.Align(style.Center), style.NoShrink(true),
		).Children(func() {
			tabBtn := func(id, lbl, badge string) {
				active := tab == id
				fg, fw := theme.Ink2, style.Weight(500)
				barCol := style.Transparent
				if active {
					fg, fw = accent.Primary, style.Weight(600)
					barCol = accent.Primary
				}
				ui.Column().Key("c-rd-tab-"+id).Style(
					style.Padding(6, 7, 0, 7), style.Gap(5), style.Align(style.Center),
					style.Radius(8), style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
						ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
						if badge != "" {
							ui.Box().Style(style.Padding(0, 5), style.Radius(999), style.Background(accent.Container)).Children(func() {
								ui.Text(badge).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(accent.OnContainer))
							})
						}
					})
					ui.Box().Style(style.Width(22), style.Height(2), style.Radius(1), style.Background(barCol))
				}).OnClick(func() {
					s.console.rightDrawerTab = id
					if id != "btw" {
						s.console.sideTaskPaneOpen = false
					}
					s.invalidateRight()
				})
			}
			todoBadgeStr := ""
			if todoBadge > 0 {
				todoBadgeStr = fmt.Sprint(todoBadge)
			}
			tabBtn("cites", s.tr("引用", "Cites"), "")
			tabBtn("files", s.tr("成果", "Files"), "")
			tabBtn("todos", s.tr("待办", "Todos"), todoBadgeStr)
			tabBtn("team", s.tr("动态", "Feed"), "")
			if s.hasBotConfigDrawerTab() {
				tabBtn("botcfg", s.tr("Bot 配置", "Bot Config"), "")
			}
			if s.hasActiveIMExchangeDrawer() {
				tabBtn("im-exchange", s.tr("交涉记录", "Liaison"), "")
			}
			if hasBTW {
				btwBadge := ""
				if len(sideTasks) > 0 {
					btwBadge = fmt.Sprint(len(sideTasks))
				}
				tabBtn("btw", s.tr("支线", "BTW"), btwBadge)
			}

			ui.Spacer()

			iconBtn("c-rd-close", s.tr("关闭右侧边栏", "Close Right Drawer"), iconClose, iconStyle{
				size: 26, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 14,
			}).OnClick(func() {
				s.console.rightDrawerOpen = false
				s.console.sideTaskPaneOpen = false
				s.invalidate()
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		// Dynamic /btw side-task tab embeds full-height body (own scroll + composer)
		if tab == "btw" && hasBTW {
			s.consoleSideTaskBody()
			return
		}

		// Scrollable Drawer Body
		ui.ScrollView().Key("c-rd-scroll-"+tab).TrackScroll(s.consoleScrollState("right-drawer:"+tab)).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Padding(14, 14, 24, 14), style.Gap(10)).Children(func() {
				switch tab {
				case "botcfg":
					s.consoleRightDrawerBotConfig()
				case "im-exchange":
					s.consoleRightDrawerIMExchange()
				case "files":
					s.consoleRightDrawerFiles()
				case "todos":
					s.consoleRightDrawerTodos()
				case "team":
					s.consoleRightDrawerTeam()
				default:
					s.consoleRightDrawerCites()
				}
			})
		})
	})
}

func (s *Shell) sessionDrawerTodos(sessID string) ([]apps.InboxItem, []apps.Todo) {
	sid := strings.TrimSpace(sessID)
	if sid == "" {
		sid = mainSessionID
	}
	var inboxOut []apps.InboxItem
	if s.data != nil && s.data.Inbox != nil {
		for _, it := range s.data.Inbox.List("", apps.InboxPending) {
			if strings.TrimSpace(it.SessionID) == sid {
				inboxOut = append(inboxOut, it)
			}
		}
	}
	var todosOut []apps.Todo
	if s.data != nil && s.data.Todos != nil {
		for _, td := range s.data.Todos.List(apps.FilterOpen) {
			if strings.TrimSpace(td.SessionID) == sid {
				todosOut = append(todosOut, td)
			}
		}
	}
	return inboxOut, todosOut
}

func (s *Shell) consoleRightDrawerTodos() {
	accent := s.consoleAccent()
	parentID := s.sess.activeID
	if parentID == "" {
		parentID = mainSessionID
	}
	pendingInbox, openTodos := s.sessionDrawerTodos(parentID)

	ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
		ui.Text(s.tr("当前会话待办", "Session Todos")).Style(
			style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.Grow(1),
		)
		ui.Box().Style(
			style.Padding(2, 8), style.Radius(999), style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("前往全部待办", "Open All Todos")).Children(func() {
			ui.Text(s.tr("全部 →", "All →")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
		}).OnClick(func() {
			s.consoleSwitchView(cViewInbox)
		})
	})

	if len(pendingInbox) == 0 && len(openTodos) == 0 {
		ui.Column().Key("c-rd-todos-empty").Style(
			style.Padding(20, 14), style.Radius(14), style.Gap(6),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Text(s.tr("当前会话暂无待办", "No todos in this session")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink))
			ui.Text(s.tr("本会话中创建的待办与审批会显示在这里，不会混入其他会话或全局收件箱。", "Todos and approvals created in this conversation appear here.")).Style(
				style.FontSize(11), style.LineHeight(1.5), style.TextColor(theme.Ink3),
			)
		})
		return
	}

	// 1. Pending Approvals / A2A Collaboration items
	if len(pendingInbox) > 0 {
		ui.Text(fmt.Sprintf(s.tr("待审批 / 协作（%d）", "Approvals & A2A (%d)"), len(pendingInbox))).Style(
			style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3),
		)
		for _, it := range pendingInbox {
			it := it
			ui.Column().Key("c-rd-ibx-"+it.ID).Style(
				style.Padding(10, 12), style.Radius(12), style.Gap(6),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Text(it.Title).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink))
				if strings.TrimSpace(it.Body) != "" {
					ui.Text(oneLine(it.Body, 80)).Style(style.FontSize(11), style.LineHeight(1.45), style.TextColor(theme.Ink2))
				}
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Box().Key("c-rd-ibx-ok-"+it.ID).Style(
						style.Padding(3, 10), style.Radius(999), style.Background(accent.Primary),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("批准", "Approve")).Children(func() {
						ui.Text(s.tr("批准", "Approve")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnPrimary))
					}).OnClick(func() {
						if s.data != nil && s.data.Inbox != nil {
							_, _ = s.data.Inbox.SetStatus(it.ID, apps.InboxDone, "Approved in Right Drawer")
						}
						s.consoleToast(s.tr("已批准：", "Approved: ") + it.Title)
						s.invalidate()
					})
					ui.Box().Key("c-rd-ibx-no-"+it.ID).Style(
						style.Padding(3, 10), style.Radius(999), style.Background(theme.SurfaceContainer),
						style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("忽略", "Dismiss")).Children(func() {
						ui.Text(s.tr("忽略", "Dismiss")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2))
					}).OnClick(func() {
						if s.data != nil && s.data.Inbox != nil {
							_, _ = s.data.Inbox.SetStatus(it.ID, apps.InboxSnoozed, "Snoozed in Right Drawer")
						}
						s.invalidate()
					})
				})
			})
		}
	}

	// 2. Open personal todos
	if len(openTodos) > 0 {
		ui.Text(fmt.Sprintf(s.tr("个人待办（%d）", "Personal Todos (%d)"), len(openTodos))).Style(
			style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3),
		)
		limit := min(len(openTodos), 8)
		for _, td := range openTodos[:limit] {
			td := td
			ui.Row().Key("c-rd-td-"+td.ID).Style(
				style.Padding(8, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(td.Title).Children(func() {
				ui.Box().Style(
					style.Width(14), style.Height(14), style.Radius(7),
					style.BorderWidth(1.5), style.BorderColor(theme.Outline), style.NoShrink(true),
				)
				ui.Text(td.Title).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			}).OnClick(func() {
				if s.data != nil && s.data.Todos != nil {
					_, _, _ = s.data.Todos.SetDone([]string{td.ID}, true)
				}
				s.invalidate()
			})
		}
	}
}

func (s *Shell) consoleRightDrawerCites() {
	accent := s.consoleAccent()
	cites := s.consoleCollectCitations()

	ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
		ui.Text(s.tr("上下文引用与项目依据", "Citations & Sources")).Style(
			style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.Grow(1),
		)
		ui.Box().Style(style.Padding(1, 7), style.Radius(999), style.Background(accent.Container)).Children(func() {
			ui.Text(fmt.Sprint(len(cites))).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer))
		})
	})

	if len(cites) == 0 {
		ui.Column().Key("c-rd-cites-empty").Style(
			style.Padding(20, 14), style.Radius(14), style.Gap(6),
			style.Background(theme.SurfaceLowest), style.Align(style.Center),
		).Children(func() {
			ui.Icon(lucide.BookOpen()).Style(style.FontSize(18), style.TextColor(theme.Ink3))
			ui.Text(s.tr("暂无上下文引用依据", "No citations recorded yet")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(s.tr("关联项目空间或完成对话轮次后，此处会列出引用的源文件与上下文依据。", "Mounted project sources and context citations appear here.")).Style(
				style.FontSize(12.5), style.TextColor(theme.Ink3), style.LineHeight(1.5),
			)
		})
		return
	}

	for i, item := range cites {
		i, item := i, item
		focused := s.console.focusedCiteIdx == i
		var kindLbl string
		switch item.Kind {
		case "project_file", "source":
			kindLbl = s.tr("项目文件", "Project File")
		case "wiki":
			kindLbl = s.tr("Wiki", "Wiki")
		case "project_wiki":
			kindLbl = s.tr("项目 Wiki", "Project Wiki")
		case "memory":
			kindLbl = s.tr("历史记忆", "History Memory")
		case "project":
			kindLbl = s.tr("项目上下文", "Project")
		default:
			kindLbl = s.tr("参考来源", "Reference")
		}
		cardSt := style.Of(
			style.Padding(11, 12), style.Radius(14), style.Gap(7),
			style.Background(theme.SurfaceLowest),
			style.Cursor(style.CursorPointer),
		)
		if focused {
			cardSt = style.Of(cardSt, style.BorderWidth(1), style.BorderColor(accent.Primary))
		}
		ui.Column().Key(fmt.Sprintf("c-rd-cite-%d", i)).Style(cardSt).Children(func() {
			ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
				// Clean 18x18 circular number badge (PrimaryContainer)
				ui.Box().Style(style.Width(18), style.Height(18), style.Radius(9), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
					ui.Text(fmt.Sprint(i+1)).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
				})
				ui.Text(item.Title).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
				ui.Box().Style(style.Padding(2, 6), style.Radius(6), style.Background(theme.SurfaceLow), style.NoShrink(true)).Children(func() {
					ui.Text(kindLbl).Style(style.FontSize(10), style.FontWeight(500), style.TextColor(theme.Ink3))
				})
			})
			if item.Excerpt != "" {
				ui.Box().Style(
					style.Width(style.Fill), style.Padding(7, 9), style.Radius(10),
					style.Background(theme.SurfaceLow),
				).Children(func() {
					ui.Text(item.Excerpt).Style(style.FontSize(11), style.LineHeight(1.5), style.TextColor(theme.Ink2))
				})
			}
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				if item.Subtitle != "" {
					ui.Text(item.Subtitle).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1), style.SingleLine(true))
				} else {
					ui.Spacer()
				}
				if item.ProjectID != "" {
					ui.Box().Key(fmt.Sprintf("c-rd-cite-jump-%d", i)).Style(
						style.Padding(2, 8), style.Radius(999), style.Hover(style.Background(theme.SurfaceHigh)),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(s.tr("查看项目", "Open Project")).Children(func() {
						ui.Text(fmt.Sprintf(s.tr("查看 %s →", "Open %s →"), item.ProjectName)).Style(
							style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary), style.SingleLine(true),
						)
					}).OnClick(func() {
						s.console.activeProjectID = item.ProjectID
						s.consoleSwitchView(cViewProjectDetail)
					})
				}
			})
		}).OnClick(func() {
			s.console.focusedCiteIdx = i
			s.invalidate()
		})
	}
}

func (s *Shell) consoleRightDrawerFiles() {
	accent := s.consoleAccent()
	sid := s.activeSessID()
	now := time.Now()
	if s.console.rdFilesCacheSessID != sid || now.Sub(s.console.rdFilesCacheAt) > 1200*time.Millisecond {
		var versioned []artifact.Artifact
		if s.artifactSvc != nil {
			if list, err := s.artifactSvc.List(artifact.ListFilter{}); err == nil {
				for _, a := range list {
					if a.SessionID != "" && a.SessionID != sid {
						continue
					}
					versioned = append(versioned, a)
				}
			}
		}
		var cards []apps.CardArtifact
		var files []apps.FileArtifact
		if s.data != nil && s.data.Artifacts != nil {
			cards = s.data.Artifacts.ListCards("", "")
			if s.mem != nil {
				files = s.data.Artifacts.ListFiles(s.mem.Root(), "", "")
			}
		}
		s.console.rdFilesCacheSessID = sid
		s.console.rdFilesCacheAt = now
		s.console.rdFilesCacheVersioned = versioned
		s.console.rdFilesCacheCards = cards
		s.console.rdFilesCacheFiles = files
	}
	versioned := s.console.rdFilesCacheVersioned
	cards := s.console.rdFilesCacheCards
	files := s.console.rdFilesCacheFiles

	totalCount := len(versioned) + len(cards) + len(files)
	ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
		ui.Text(fmt.Sprintf(s.tr("交付成果 (%d)", "Deliverables (%d)"), totalCount)).Style(
			style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.Grow(1),
		)
		ui.Box().Key("c-rd-res-jump").Style(
			style.Padding(3, 9), style.Radius(999), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(s.tr("前往成果库", "Open Artifacts")).Children(func() {
			ui.Text(s.tr("前往成果库 →", "Artifacts →")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
		}).OnClick(func() {
			s.consoleSwitchView(cViewResources)
		})
	})

	if totalCount == 0 {
		ui.Column().Key("c-rd-files-empty").Style(
			style.Padding(20, 14), style.Radius(14), style.Gap(6),
			style.Background(theme.SurfaceLowest), style.Align(style.Center),
		).Children(func() {
			ui.Icon(lucide.Layers()).Style(style.FontSize(18), style.TextColor(theme.Ink3))
			ui.Text(s.tr("暂无正式交付成果", "No deliverables yet")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(s.tr("Agent 生成的正式文档、表格和交互卡片将沉淀至成果库，与文件严格分离。", "Agent deliverables live in Artifacts, strictly separate from Files.")).Style(
				style.FontSize(12.5), style.TextColor(theme.Ink3), style.LineHeight(1.5),
			)
		})
		return
	}

	for _, a := range versioned {
		a := a
		kind := strings.ToUpper(artifactKind(a))
		ui.Row().Key("c-rd-art-"+a.ID).Group().Style(
			style.Padding(10, 12), style.Radius(12), style.Gap(9), style.Align(style.Center),
			style.Background(theme.SurfaceLowest),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(a.Title).Children(func() {
			ui.Box().Style(style.Width(28), style.Height(28), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
				ui.Icon(lucide.FileText()).Style(style.FontSize(13), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(a.Title).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
				meta := kind
				if !a.UpdatedAt.IsZero() {
					meta += " · " + a.UpdatedAt.Format("01-02 15:04")
				}
				ui.Text(meta).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
			})
			ui.Icon(lucide.ArrowUpRight()).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.GroupHover(style.TextColor(theme.Ink)), style.NoShrink(true))
		}).OnClick(func() {
			_ = s.artifacts().Open(OpenArtifactIntent{SessionID: sid, ArtifactID: a.ID, Origin: "chat"})
		})
	}

	for _, fa := range files {
		fa := fa
		ui.Row().Key("c-rd-fa-"+fa.ID).Group().Style(
			style.Padding(10, 12), style.Radius(12), style.Gap(9), style.Align(style.Center),
			style.Background(theme.SurfaceLowest),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(fa.Name).Children(func() {
			ui.Box().Style(style.Width(28), style.Height(28), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
				ui.Icon(lucide.FileText()).Style(style.FontSize(13), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(fa.Name).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
				meta := fmt.Sprintf("%d B · %s", fa.Size, fa.ModTime.Format("01-02 15:04"))
				if fa.ProjectID != "" {
					meta = fa.ProjectID + " · " + meta
				}
				ui.Text(meta).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
			})
			ui.Icon(lucide.ArrowUpRight()).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.GroupHover(style.TextColor(theme.Ink)), style.NoShrink(true))
		}).OnClick(func() {
			_ = s.artifacts().Open(OpenArtifactIntent{SessionID: sid, Path: fa.Path, Origin: "library"})
		})
	}

	for _, ca := range cards {
		ca := ca
		ui.Row().Key("c-rd-ca-"+ca.ID).Group().Style(
			style.Padding(10, 12), style.Radius(12), style.Gap(9), style.Align(style.Center),
			style.Background(theme.SurfaceLowest),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(ca.Title).Children(func() {
			ui.Box().Style(style.Width(28), style.Height(28), style.Radius(8), style.Background(theme.SurfaceLow), style.NoShrink(true)).Children(func() {
				ui.Icon(lucide.Layers()).Style(style.FontSize(13), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(ca.Title).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
				meta := s.tr("交互卡片", "Card Artifact") + " · " + ca.UpdatedAt.Format("01-02 15:04")
				ui.Text(meta).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
			})
			ui.Icon(lucide.ArrowUpRight()).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.GroupHover(style.TextColor(theme.Ink)), style.NoShrink(true))
		}).OnClick(func() {
			s.reopenArtifactCardSync(ca.Card)
		})
	}
}

// sessionDrawerActivity returns activity strictly belonging to sessID:
//   - For Main Chat ("main"): returns global inbox items + global A2A visibility.
//   - For Side Chats / non-main sessions: returns ONLY inbox items and
//     background tasks created by sessID (never leaking global inbox or A2A).
func (s *Shell) sessionDrawerActivity(sessID string) (inboxItems []apps.InboxItem, bgTasks []agent.BGTask, isMain bool) {
	sid := normalizeSessID(sessID)
	isMain = sid == mainSessionID
	if s.data != nil && s.data.Inbox != nil {
		allInbox := s.data.Inbox.List("all", "all")
		if isMain {
			inboxItems = allInbox
		} else {
			for _, it := range allInbox {
				if strings.TrimSpace(it.SessionID) == sid {
					inboxItems = append(inboxItems, it)
				}
			}
		}
	}
	for _, t := range s.allBGTasks() {
		if isMain {
			if t.OriginSessionID == "" || t.OriginSessionID == mainSessionID {
				bgTasks = append(bgTasks, t)
			}
		} else if t.OriginSessionID == sid {
			bgTasks = append(bgTasks, t)
		}
	}
	return inboxItems, bgTasks, isMain
}

func (s *Shell) consoleRightDrawerTeam() {
	accent := s.consoleAccent()
	sid := s.activeSessID()
	inboxItems, bgTasks, isMain := s.sessionDrawerActivity(sid)

	if !isMain {
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("当前会话动态 (%d)", "Session Activity (%d)"), len(bgTasks)+len(inboxItems))).Style(
				style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.Grow(1),
			)
		})

		if len(bgTasks) == 0 && len(inboxItems) == 0 {
			ui.Column().Key("c-rd-sess-act-empty").Style(
				style.Padding(20, 14), style.Radius(14), style.Gap(6),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Text(s.tr("当前会话暂无动态", "No activity in this session")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink))
				ui.Text(s.tr("仅显示本会话产生的后台任务与审批动态；全局收件箱与 LAN A2A 动态仅在主聊天中查看。", "Only background tasks and approvals from this session appear here. Global inbox & LAN A2A activity live in Main Chat.")).Style(
					style.FontSize(11), style.LineHeight(1.5), style.TextColor(theme.Ink3),
				)
			})
			return
		}

		if len(bgTasks) > 0 {
			ui.Text(fmt.Sprintf(s.tr("后台任务 (%d)", "Background Tasks (%d)"), len(bgTasks))).Style(
				style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3),
			)
			for _, t := range bgTasks {
				t := t
				ui.Column().Key("c-rd-bg-"+t.ID).Style(
					style.Padding(10, 12), style.Radius(12), style.Gap(4),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(t.Title).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
						ui.Text(t.Status).Style(style.FontSize(11), style.TextColor(accent.Primary), style.NoShrink(true))
					})
					if strings.TrimSpace(t.Summary) != "" {
						ui.Text(consoleExcerpt(t.Summary, 76)).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.SingleLine(true))
					} else if strings.TrimSpace(t.ActiveTool) != "" {
						ui.Text(s.tr("正在执行：", "Running: ")+t.ActiveTool).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
					}
				}).OnClick(func() {
					s.openFragment("builtin:tasks", nil, "user")
				})
			}
		}

		if len(inboxItems) > 0 {
			ui.Text(fmt.Sprintf(s.tr("会话审批与动态 (%d)", "Session Approvals & Events (%d)"), len(inboxItems))).Style(
				style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3),
			)
			limit := min(8, len(inboxItems))
			for i := 0; i < limit; i++ {
				s.renderRightDrawerInboxRow(inboxItems[i], accent)
			}
		}
		return
	}

	// Main Chat only: LAN A2A Node status + Peers + Recent A2A + Global Inbox Activity
	var st a2a.StatusSnapshot
	var peers []a2a.Peer
	var a2aMsgs []a2a.Message
	if s.a2aNode != nil {
		st = s.a2aNode.Status()
		peers = s.a2aNode.Peers()
		a2aMsgs = s.a2aNode.Messages("", 5)
	}

	ui.Column().Key("c-rd-a2a-box").Style(
		style.Padding(11, 12), style.Radius(14), style.Gap(8),
		style.Background(theme.SurfaceLowest),
	).Children(func() {
		ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
			dotCol := theme.Ink3
			lbl := s.tr("LAN A2A 未启动", "LAN A2A Offline")
			if st.Running {
				dotCol = theme.Seed(theme.SeedMoss).Primary
				lbl = s.tr("LAN A2A 在线", "LAN A2A Online")
			}
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(dotCol), style.NoShrink(true))
			ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1))
			ui.Text(fmt.Sprintf(s.tr("%d 同事", "%d peers"), len(peers))).Style(style.FontSize(11), style.TextColor(theme.Ink3))
		})
		if len(peers) == 0 {
			ui.Text(s.tr("暂未发现局域网在线同事节点，可在设置中开启或手动探测。", "No LAN peers discovered yet. Manage peers in Settings.")).Style(
				style.FontSize(11), style.TextColor(theme.Ink3), style.LineHeight(1.45),
			)
		} else {
			for i, p := range peers {
				pCol := theme.Ink3
				if p.Status == "online" {
					pCol = theme.Seed(theme.SeedMoss).Primary
				}
				ui.Row().Key(fmt.Sprintf("c-rd-peer-%d", i)).Style(
					style.Padding(6, 8), style.Radius(9), style.Gap(7), style.Align(style.Center),
					style.Background(theme.SurfaceLow),
				).Children(func() {
					ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(pCol), style.NoShrink(true))
					ui.Text(p.AgentName).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
					ui.Text(p.Addr).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
				})
			}
		}
	})

	if len(a2aMsgs) > 0 {
		ui.Text(s.tr("近期 A2A 消息", "Recent A2A Messages")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
		for i, am := range a2aMsgs {
			ui.Column().Key(fmt.Sprintf("c-rd-am-%d", i)).Style(
				style.Padding(9, 11), style.Radius(12), style.Gap(3),
				style.Background(theme.SurfaceLowest),
			).Children(func() {
				who := am.FromName
				if am.Direction == "out" {
					who = "→ " + am.ToName
				}
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(who).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
					ui.Text(am.SentAt.Format("15:04")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				})
				ui.Text(consoleExcerpt(am.Body, 80)).Style(style.FontSize(11), style.TextColor(theme.Ink2))
			})
		}
	}

	// Recent Inbox items (Main Chat only)
	ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Padding(4, 0, 0, 0)).Children(func() {
		ui.Text(fmt.Sprintf(s.tr("收件箱动态 (%d)", "Inbox Activity (%d)"), len(inboxItems))).Style(
			style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.Grow(1),
		)
		ui.Box().Key("c-rd-ibx-jump").Style(
			style.Padding(3, 9), style.Radius(999), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(s.tr("打开待办", "Open Inbox")).Children(func() {
			ui.Text(s.tr("打开待办 →", "Inbox →")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
		}).OnClick(func() {
			s.consoleSwitchView(cViewInbox)
		})
	})

	if len(inboxItems) == 0 {
		ui.Text(s.tr("收件箱暂无动态记录", "No inbox items yet")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3), style.Padding(6, 2))
		return
	}
	limit := min(8, len(inboxItems))
	for i := 0; i < limit; i++ {
		s.renderRightDrawerInboxRow(inboxItems[i], accent)
	}
}

func (s *Shell) renderRightDrawerInboxRow(it apps.InboxItem, accent theme.SeedPalette) {
	ui.Column().Key("c-rd-ibx-"+it.ID).Style(
		style.Padding(10, 12), style.Radius(12), style.Gap(4),
		style.Background(theme.SurfaceLowest),
		style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
	).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			kindLbl := consoleInboxKindLabel(s, it.Kind)
			ui.Box().Style(style.Padding(1, 7), style.Radius(6), style.Background(accent.Container)).Children(func() {
				ui.Text(kindLbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer))
			})
			stLbl := s.tr("待处理", "Pending")
			if it.Status == apps.InboxDone {
				stLbl = s.tr("已处理", "Done")
			} else if it.Status == apps.InboxSnoozed {
				stLbl = s.tr("稍后", "Snoozed")
			}
			ui.Text(stLbl).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1))
			ui.Text(it.UpdatedAt.Format("15:04")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
		})
		ui.Text(it.Title).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
		if it.Resolution != "" {
			ui.Text("✓ "+it.Resolution).Style(style.FontSize(11), style.TextColor(accent.Primary), style.SingleLine(true))
		} else if it.Body != "" {
			ui.Text(consoleExcerpt(it.Body, 76)).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.SingleLine(true))
		}
	}).OnClick(func() {
		s.consoleSwitchView(cViewInbox)
	})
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
			s.openNewWorkbenchModal("")
		}},
		{"chat.actionCard", func() {
			s.switchSession(mainSessionID)
			s.consoleSwitchView(cViewChat)
		}},
		{"domain.registry", func() { s.consoleSwitchView(cViewSettings) }},
	}

	ui.Column().Key("c-xray-banner").Style(style.Width(style.Fill), style.NoShrink(true), style.Padding(0, 10, 6, 10)).Children(func() {
		ui.Row().Style(
			style.Width(style.Fill), style.Padding(7, 14), style.Gap(8), style.Align(style.Center), style.Radius(14),
			style.Background(theme.SurfaceContainer), style.Wrap(true),
		).Children(func() {
			ui.Row().Style(style.Gap(5), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				ui.Icon(lucide.ScanEye()).Style(style.FontSize(13), style.TextColor(accent.Primary))
				ui.Text(s.tr("架构透视", "Architecture X-Ray")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(accent.Primary))
			})
			ui.Row().Style(style.Gap(6), style.Wrap(true), style.Grow(1), style.MinWidth(0)).Children(func() {
				for _, sl := range slots {
					sl := sl
					ui.Box().Key("c-xray-slot-"+sl.name).Style(
						style.Padding(2, 9), style.Radius(8),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderStyle(style.Dashed), style.BorderColor(accent.Primary),
						style.Hover(style.Background(theme.SecContainer)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(sl.name).Children(func() {
						ui.Text(sl.name).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary), style.SingleLine(true))
					}).OnClick(sl.jump)
				}
			})
			iconBtn("c-xray-close", s.tr("退出架构透视", "Close X-Ray"), iconClose, iconStyle{
				size: 22, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 12,
			}).OnClick(func() {
				s.console.xrayMode = false
				s.invalidate()
			})
		})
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
	feedMode := s.console.feedMode
	if feedMode == "" {
		feedMode = "rich"
	}

	// Filter substantive context receipts only (skip trivial greetings/prompts)
	var cleanReceipts []memory.ContextReceipt
	seenRcp := map[string]bool{}
	for _, r := range receipts {
		lbl := sanitizeCiteText(r.PromptPreview)
		if isTrivialReceiptTitle(lbl) || seenRcp[lbl] {
			continue
		}
		seenRcp[lbl] = true
		cleanReceipts = append(cleanReceipts, r)
	}

	ui.Box().Key("c-feed-scrim").Style(
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
		style.Background(style.RGBA(26, 28, 33, 0.32)), style.ZIndex(50),
		style.Align(style.Center), style.Justify(style.Center),
	).OnClick(closeFeed).Children(func() {
		ui.Column().Key("c-feed-card").Style(
			style.Width(560), style.MaxHeight(600), style.Radius(28), style.Overflow(style.Clip),
			style.Background(theme.SurfaceLow),
			style.Shadow(theme.PopShadow),
		).OnClick(func() {}).Children(func() {
			// Header with 「图文 / 简要」 mode switch + Close
			ui.Row().Style(style.Padding(16, 20), style.Align(style.Center), style.Gap(10), style.NoShrink(true)).Children(func() {
				ui.Box().Style(style.Width(28), style.Height(28), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
					ui.Icon(lucide.Rss()).Style(style.FontSize(14), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(s.tr("工作区与团队动态", "Workspace & Team Feed")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("按帖子流整理项目进展、团队协作与知识更新", "Curated project updates, team handoffs, and insights")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				})
				// 图文 / 简要 mode switch (MD3 secondaryContainer)
				ui.Row().Key("c-feed-mode").Style(
					style.Padding(3), style.Radius(999), style.Gap(2), style.Background(theme.SurfaceContainer), style.NoShrink(true),
				).Children(func() {
					modePill := func(id, lbl string) {
						act := feedMode == id
						bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
						if act {
							bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
						}
						st := style.Of(
							style.Padding(4, 11), style.Radius(999), style.Background(bg),
							style.Cursor(style.CursorPointer),
						)
						ui.Box().Key("c-feed-m-" + id).Style(st).Role(ui.RoleButton).Label(lbl).Children(func() {
							ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(fw), style.TextColor(fg))
						}).OnClick(func() {
							s.console.feedMode = id
							s.invalidate()
						})
					}
					modePill("rich", s.tr("图文", "Rich"))
					modePill("brief", s.tr("简要", "Brief"))
				})
				iconBtn("c-feed-close", s.tr("关闭动态面板", "Close Feed"), iconClose, iconStyle{
					size: 28, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 14,
				}).OnClick(closeFeed)
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

			// Quiet top status strip (projects + online A2A peers)
			ui.Row().Style(
				style.Padding(8, 20), style.Gap(12), style.Align(style.Center),
				style.Background(theme.SurfaceLow), style.NoShrink(true),
			).Children(func() {
				dotCol := theme.Ink3
				a2aTxt := fmt.Sprintf(s.tr("在线 A2A 同事节点：%d", "Online A2A Peers: %d"), a2aSt.OnlinePeers)
				if a2aSt.Running {
					dotCol = theme.Seed(theme.SeedMoss).Primary
				}
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(dotCol))
					ui.Text(a2aTxt).Style(style.FontSize(11), style.TextColor(theme.Ink2))
				})
				ui.Text("·").Style(style.FontSize(11), style.TextColor(theme.Ink3))
				ui.Text(fmt.Sprintf(s.tr("活跃项目 %d", "%d projects"), len(projects))).Style(style.FontSize(11), style.TextColor(theme.Ink2))
				ui.Spacer()
				ui.Box().Key("c-feed-all-ibx").Style(
					style.Padding(2, 8), style.Radius(999), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("前往待办 →", "Open Inbox →")).Children(func() {
					ui.Text(s.tr("前往待办 →", "Open Inbox →")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
				}).OnClick(func() {
					s.consoleSwitchView(cViewInbox)
				})
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

			// Post-card feed stream (Lowest cards on SurfaceLow dialog, zero shadow)
			ui.ScrollView().Key("c-feed-scroll").TrackScroll(s.consoleScrollState("feed-drawer")).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.Background(theme.SurfaceLow)).Children(func() {
				ui.Column().Style(style.Padding(14, 18, 20, 18), style.Gap(10)).Children(func() {
					postCard := func(key, source, ts, title, body, ctaLbl string, onClick func()) {
						if feedMode == "brief" {
							ui.Row().Key(key).Style(
								style.Padding(10, 12), style.Radius(14), style.Gap(8), style.Align(style.Center),
								style.Background(theme.SurfaceLowest),
								style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(title).Children(func() {
								ui.Box().Style(style.Padding(2, 7), style.Radius(6), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
									ui.Text(source).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer))
								})
								ui.Text(title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
								if ts != "" {
									ui.Text(ts).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
								}
							}).OnClick(onClick)
							return
						}
						ui.Column().Key(key).Style(
							style.Padding(13, 15), style.Radius(16), style.Gap(7),
							style.Background(theme.SurfaceLowest),
							style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(title).Children(func() {
							ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
								ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(accent.Container)).Children(func() {
									ui.Text(source).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnContainer))
								})
								if ts != "" {
									ui.Text(ts).Style(style.FontSize(11), style.TextColor(theme.Ink3))
								}
								ui.Spacer()
								if ctaLbl != "" {
									ui.Text(ctaLbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
								}
							})
							ui.Text(title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
							if body != "" {
								ui.Text(body).Style(style.FontSize(12.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
							}
						}).OnClick(onClick)
					}

					// 1. Active Project Update Posts
					for i := 0; i < min(4, len(projects)); i++ {
						p := projects[i]
						summary := strings.TrimSpace(p.Description)
						if summary == "" {
							summary = fmt.Sprintf(s.tr("已归档 %d 份项目资料，可随时进入项目工作区继续协作。", "%d project sources indexed and ready."), p.SourceCount)
						}
						postCard("c-feed-p-"+p.ID, s.tr("项目进展", "Project"), p.UpdatedAt.Format("01-02 15:04"), p.Title, consoleExcerpt(summary, 110), s.tr("进入项目 →", "Open →"), func() {
							s.console.activeProjectID = p.ID
							s.consoleSwitchView(cViewProjectDetail)
						})
					}

					// 2. Team Collaboration / Inbox Posts
					for i := 0; i < min(4, len(pendingInbox)); i++ {
						it := pendingInbox[i]
						from := strings.TrimSpace(it.FromName)
						if from == "" {
							from = consoleInboxKindLabel(s, it.Kind)
						}
						postCard("c-feed-ibx-"+it.ID, from, it.CreatedAt.Format("15:04"), it.Title, consoleExcerpt(it.Body, 110), s.tr("前往处理 →", "Review →"), func() {
							s.consoleSwitchView(cViewInbox)
						})
					}

					// 3. Substantive Knowledge / Context Posts
					for i := 0; i < min(3, len(cleanReceipts)); i++ {
						r := cleanReceipts[i]
						lbl := sanitizeCiteText(r.PromptPreview)
						postCard(fmt.Sprintf("c-feed-rcp-%d", i), s.tr("知识动态", "Insight"), r.Timestamp.Format("15:04"), lbl, s.tr("已同步至本地上下文与引用依据，点击可在侧栏查看完整溯源。", "Indexed in workspace context and ready to inspect."), s.tr("查看溯源 →", "Inspect →"), func() {
							s.console.feedOpen = false
							s.switchSession(mainSessionID)
							s.console.view = cViewChat
							s.console.sideTaskPaneOpen = false
							s.console.rightDrawerOpen = true
							s.console.rightDrawerTab = "cites"
							s.invalidate()
						})
					}

					// 4. Online Peers summary pills if any connected
					if len(peers) > 0 {
						ui.Row().Style(style.Gap(6), style.Wrap(true), style.Padding(4, 0)).Children(func() {
							for i, p := range peers {
								pCol := theme.Ink3
								if p.Status == "online" {
									pCol = theme.Seed(theme.SeedMoss).Primary
								}
								ui.Row().Key(fmt.Sprintf("c-feed-peer-%d", i)).Style(
									style.Padding(5, 10), style.Radius(999), style.Gap(6), style.Align(style.Center),
									style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
								).Children(func() {
									ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(pCol))
									ui.Text(p.AgentName).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink))
								})
							}
						})
					}

					if len(projects) == 0 && len(pendingInbox) == 0 && len(cleanReceipts) == 0 {
						ui.Column().Style(style.Padding(32, 16), style.Align(style.Center), style.Gap(6)).Children(func() {
							ui.Icon(lucide.Rss()).Style(style.FontSize(22), style.TextColor(theme.Ink3))
							ui.Text(s.tr("暂无新动态", "No updates yet")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
							ui.Text(s.tr("创建项目或收到团队协作消息后，Agent 会按帖子流汇总在这里。", "Project updates and team handoffs will appear here as curated posts.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
						})
					}
				})
			})

			// Footer
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
			ui.Row().Style(style.Padding(12, 20), style.Align(style.Center), style.Justify(style.End), style.Gap(8), style.NoShrink(true)).Children(func() {
				ui.Box().Key("c-feed-foot-close").Style(
					style.Height(32), style.Padding(0, 18), style.Radius(999),
					style.Background(accent.Primary), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("关闭", "Close")).Children(func() {
					ui.Text(s.tr("关闭", "Close")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
				}).OnClick(closeFeed)
			})
		})
	})
}

// ==================== NEW WORKBENCH MODAL (OPTIONAL LOCAL WORKDIR) ====================

func expandLocalWorkDir(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, strings.TrimPrefix(p, "~/"))
			}
		}
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("目录不存在：%s", abs)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("路径不是目录：%s", abs)
	}
	return abs, nil
}

func (s *Shell) consoleNewWorkbenchModal() {
	accent := s.consoleAccent()
	nameSig := s.strSig("console:newwb-name", &s.console.newWBName)
	dirSig := s.strSig("console:newwb-workdir", &s.console.newWBWorkDir)

	closeModal := func() {
		s.console.newWBOpen = false
		s.console.newWBErr = ""
		s.invalidate()
	}

	browseDir := func() {
		title := s.tr("选择本地工作目录", "Choose Local Working Directory")
		defaultPath := ""
		if cur := strings.TrimSpace(dirSig.Peek()); cur != "" {
			if abs, err := expandLocalWorkDir(cur); err == nil && abs != "" {
				defaultPath = abs
			}
		}
		if defaultPath == "" {
			if home, err := os.UserHomeDir(); err == nil {
				defaultPath = home
			}
		}
		if s.pickFolder != nil {
			picked, err := s.pickFolder(title, defaultPath)
			if err != nil {
				s.console.newWBErr = err.Error()
				s.invalidate()
				return
			}
			if strings.TrimSpace(picked) != "" {
				s.console.newWBErr = ""
				s.setStr("console:newwb-workdir", &s.console.newWBWorkDir, strings.TrimSpace(picked))
				s.invalidate()
			}
			return
		}
		go func() {
			paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
				Title:             title,
				DefaultPath:       defaultPath,
				ButtonLabel:       s.tr("选择此目录", "Select Folder"),
				Directory:         true,
				CreateDirectories: true,
			})
			if err != nil || len(paths) == 0 || strings.TrimSpace(paths[0]) == "" {
				return
			}
			picked := strings.TrimSpace(paths[0])
			mygo.RunOnMain(func() {
				s.console.newWBErr = ""
				s.setStr("console:newwb-workdir", &s.console.newWBWorkDir, picked)
				s.invalidate()
			})
		}()
	}

	submit := func() {
		name := strings.TrimSpace(nameSig.Peek())
		if name == "" {
			name = strings.TrimSpace(s.console.newWBName)
		}
		isCloudWB := s.console.newWBRunner == botroster.RunnerCloud
		var workDir string
		if !isCloudWB {
			rawDir := strings.TrimSpace(dirSig.Peek())
			if rawDir == "" {
				rawDir = strings.TrimSpace(s.console.newWBWorkDir)
			}
			var err error
			workDir, err = expandLocalWorkDir(rawDir)
			if err != nil {
				s.console.newWBErr = err.Error()
				s.invalidate()
				return
			}
		}
		s.console.newWBErr = ""
		rec := s.StartWorkbenchSession(name)
		if isCloudWB {
			if target := s.sessionByID(rec.ID); target != nil {
				s.resetScope(target, control.SyncModeServer)
				s.saveSessions()
			}
		} else if workDir != "" {
			for i := range s.sess.records {
				if s.sess.records[i].ID == rec.ID {
					s.sess.records[i].WorkDir = workDir
					break
				}
			}
			s.saveSessions()
			_ = s.bizSetWorkbenchDir(rec.ID, workDir)
			s.RestartSessionBackend(rec.ID)
			s.wbInvalidateGitCache()
			s.refreshWorkbenchDiff()
		}
		s.setStr("console:newwb-name", &s.console.newWBName, "")
		s.setStr("console:newwb-workdir", &s.console.newWBWorkDir, "")
		s.consoleToast(fmt.Sprintf(s.tr("已创建工作台「%s」", "Created workbench %q"), rec.Title))
	}

	ui.Box().Key("c-newwb-scrim").Style(
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
		style.Background(style.RGBA(18, 20, 26, 0.40)), style.ZIndex(52),
		style.Align(style.Center), style.Justify(style.Center),
	).OnClick(closeModal).Children(func() {
		ui.Column().Key("c-newwb-card").Style(
			style.Width(476), style.Padding(22, 24), style.Radius(28), style.Gap(14),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(theme.PopShadow),
		).OnClick(func() {}).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Box().Style(style.Width(28), style.Height(28), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
					ui.Icon(lucide.Folder()).Style(style.FontSize(14), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(s.tr("新建工作台会话", "New Workbench Session")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("专注深度执行、Diff 审阅与终端轨迹", "Focused execution thread with Diff review and terminal trace")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				})
				iconBtn("c-newwb-close", s.tr("关闭弹窗", "Close modal"), iconClose, iconStyle{
					size: 28, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 14,
				}).OnClick(closeModal)
			})

			ui.Column().Style(style.Gap(5)).Children(func() {
				ui.Text(s.tr("工作台名称", "Session Name")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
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
					style.Width(style.Fill), style.Height(36), style.Padding(0, 12), style.Radius(12),
					style.FontSize(13), style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
				)
			})

			s.renderRunnerPickerRow("c-newwb-runner", s.console.newWBRunner, func(r string) {
				s.console.newWBRunner = r
				s.console.newWBErr = ""
				s.invalidate()
			})

			if s.console.newWBRunner != botroster.RunnerCloud {
				ui.Column().Style(style.Gap(5)).Children(func() {
					ui.Text(s.tr("本地工作目录（可选，留空使用当前会话目录）", "Local Working Directory (Optional, defaults to session dir)")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						s.bindInput("console:newwb-workdir", &s.console.newWBWorkDir, nil).
							Placeholder(s.tr("例如：~/projects/my-repo（留空使用默认工作区）", "e.g., ~/projects/my-repo (leave empty for default workspace)")).
							OnTextKey(func(k ui.TextKey) bool {
								if k.Key == ui.KeyEnter && k.Mods == 0 {
									s.console.newWBWorkDir = k.Text()
									submit()
									return true
								}
								return false
							}).Key("c-newwb-workdir").Style(
							style.Grow(1), style.MinWidth(0), style.Height(36), style.Padding(0, 12), style.Radius(12),
							style.Font(mono), style.FontSize(12.5), style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
						)
						ui.Row().Key("c-newwb-browse").Style(
							style.Height(36), style.Padding(0, 12), style.Radius(12), style.Gap(5),
							style.Align(style.Center), style.NoShrink(true),
							style.Background(accent.Container), style.BorderWidth(1), style.BorderColor(theme.Line),
							style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(s.tr("选择本地工作目录", "Choose Local Working Directory")).Children(func() {
							ui.Icon(lucide.FolderOpen()).Style(style.FontSize(13), style.TextColor(accent.OnContainer))
							ui.Text(s.tr("选择目录", "Browse")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(accent.OnContainer))
						}).OnClick(browseDir)
					})
					if s.console.newWBErr != "" {
						ui.Text(s.console.newWBErr).Key("c-newwb-err").Style(style.FontSize(11), style.TextColor(theme.ErrFg))
					}
				})
			}

			ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
				ui.Box().Key("c-newwb-cancel").Style(
					style.Padding(7, 14), style.Radius(999), style.Background(style.Transparent),
					style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("取消", "Cancel")).Children(func() {
					ui.Text(s.tr("取消", "Cancel")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
				}).OnClick(closeModal)

				s.consolePrimaryBtn("c-newwb-create", s.tr("创建并进入", "Create & Open"), submit)
			})
		})
	})
}

// ==================== CONSOLE TRANSIENT TOAST OVERLAY ====================

// consoleToastOverlay draws the Console's toasts: a top-centre stack of
// compact pills, each swiped up (or clicked) away (calmToastStack).
func (s *Shell) consoleToastOverlay() {
	s.calmToastStack()
}
