package shell

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/mcpserver"
	"agentlite/internal/modules"
	"agentlite/internal/modules/appbuilder"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/pbhost"
	"agentlite/internal/theme"
)

const (
	artifactBuilderModuleID = appbuilder.BuiltinModuleID
	artifactBuilderPageID   = "builder"
)

func init() {
	registerBuiltinModuleInstaller(func(s *Shell) {
		s.RegisterModule(s.artifactBuilderModuleWithShell())
	})
}

type builderWebViewKey struct {
	win        *mygo.Window
	slot       string
	artifactID string
}

type builderShellState struct {
	mu                 sync.Mutex
	srv                *appbuilder.Server
	ownArtSvc          *artifact.Service
	selectedID         map[string]string // sessionID -> artifactID
	preferBuilder      map[string]bool   // sessionID -> prefer builder over traditional file preview
	webviews           map[builderWebViewKey]*mygo.WebView
	webviewRevIDs      map[builderWebViewKey]string
	onWinClose         map[*mygo.Window]func()
	boardAppID         string
	boardDetailOpen    bool
	boardGalleryForced bool
	galleryQuery       string
	galleryFilter      string // "all" | "primary" | "embedded"
}

var (
	builderStateMu sync.Mutex
	builderStates  = map[*Shell]*builderShellState{}
)

func (s *Shell) builderState() *builderShellState {
	builderStateMu.Lock()
	defer builderStateMu.Unlock()
	st := builderStates[s]
	if st == nil {
		st = &builderShellState{
			selectedID:    map[string]string{},
			preferBuilder: map[string]bool{},
			webviews:      map[builderWebViewKey]*mygo.WebView{},
			webviewRevIDs: map[builderWebViewKey]string{},
			onWinClose:    map[*mygo.Window]func(){},
		}
		builderStates[s] = st
	}
	return st
}

func (s *Shell) isArtifactBuilderEnabled() bool {
	if s == nil {
		return false
	}
	mod, ok := s.moduleRegistry().Lookup(artifactBuilderModuleID)
	if !ok {
		return true
	}
	return mod.Enabled
}

// IsArtifactBuilderEnabled implements mcpserver.ArtifactBuilderEnableChecker.
func (s *Shell) IsArtifactBuilderEnabled() bool {
	return s.isArtifactBuilderEnabled()
}

func (s *Shell) sharedPBHost() *pbhost.Host {
	if s == nil {
		return nil
	}
	if s.pb != nil {
		return s.pb
	}
	st := getShellAppKitState(s)
	if st != nil && st.ownPB != nil {
		return st.ownPB
	}
	return nil
}

// ArtifactBuilderServer lazily starts the pure-Go Artifacts Builder runtime
// sharing this Shell's ArtifactService, PBHost SQLite engine, ModelBroker, and
// `.almod v3` desktop module installer.
func (s *Shell) ArtifactBuilderServer() *appbuilder.Server {
	if s == nil || !s.isArtifactBuilderEnabled() {
		return nil
	}
	st := s.builderState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.srv != nil {
		return st.srv
	}

	dataRoot := filepath.Join(s.modulesDataRoot(), artifactBuilderModuleID)
	if strings.TrimSpace(s.modulesDataRoot()) == "" {
		dataRoot = filepath.Join(os.TempDir(), "agent-lite-artifacts-builder")
	}

	artSvc := s.artifactSvc
	if artSvc == nil {
		opened, err := artifact.Open(filepath.Join(dataRoot, "artifacts"))
		if err != nil {
			return nil
		}
		st.ownArtSvc = opened
		artSvc = opened
	}

	srv, err := appbuilder.NewServer(appbuilder.ServerConfig{
		ArtifactService: artSvc,
		PBHost:          s.sharedPBHost(),
		ModelBroker:     s.ModelBroker(),
		DataDir:         dataRoot,
		DarkModeFunc:    theme.IsDark,
		OnAgentRequest:  s.handleBuilderAgentRequest,
		OnPromote:       s.promoteBuilderAppToInstalledModule,
	})
	if err != nil {
		return nil
	}
	srv.SetProjectBridge(&shellBuilderProjectBridge{s: s})
	st.srv = srv
	return srv
}

func (s *Shell) promoteBuilderAppToInstalledModule(_ context.Context, artifactID string, bundle appbuilder.SourceBundle) (appbuilder.ExportModuleResult, error) {
	dataRoot := filepath.Join(s.modulesDataRoot(), artifactBuilderModuleID)
	if strings.TrimSpace(s.modulesDataRoot()) == "" {
		dataRoot = filepath.Join(os.TempDir(), "agent-lite-artifacts-builder")
	}
	ver := "1.0.0"
	if s.artifactSvc != nil && strings.TrimSpace(artifactID) != "" {
		if revs, err := s.artifactSvc.Versions(strings.TrimSpace(artifactID)); err == nil && len(revs) > 1 {
			ver = fmt.Sprintf("1.0.%d", len(revs)-1)
		}
	}
	// If already installed at or above ver, bump patch beyond the installed version so re-promotion always upgrades cleanly.
	if rt := s.moduleRuntime(); rt != nil && rt.state != nil {
		if installed, err := rt.state.ListInstalled(); err == nil {
			for modID, inst := range installed {
				if strings.EqualFold(modID, bundle.AppID) || strings.EqualFold(modID, "app-"+bundle.AppID) {
					var maj, minV, pat int
					if n, _ := fmt.Sscanf(inst.Version, "%d.%d.%d", &maj, &minV, &pat); n == 3 {
						cand := fmt.Sprintf("%d.%d.%d", maj, minV, pat+1)
						if cand >= ver {
							ver = cand
						}
					} else {
						ver = fmt.Sprintf("1.0.%d", time.Now().Unix()%100000)
					}
				}
			}
		}
	}
	dist := appbuilder.ResolveBuilderDist()
	outDir := filepath.Join(dataRoot, "exported_modules", bundle.AppID)
	arcPath := filepath.Join(dataRoot, "exported_modules", fmt.Sprintf("%s-%s.almod", bundle.AppID, ver))
	res, err := appbuilder.ExportBundleToModuleDirVersioned(bundle, dist, outDir, arcPath, ver)
	if err != nil {
		return appbuilder.ExportModuleResult{}, err
	}

	// Install & enable directly in Desktop Shell when module runtime is active
	if rt := s.moduleRuntime(); rt != nil {
		perms := []string{"storage", "lan"}
		var tiers []string
		dailyTokens := 0
		if bundle.Permissions.AllowLLM {
			perms = append(perms, "llm")
			tiers = []string{"fast", "default"}
			dailyTokens = 40000
		}
		grant := &modules.ModuleGrant{
			ModuleID:           res.ModuleID,
			GrantedPermissions: perms,
			LLMTiers:           tiers,
			DailyTokenLimit:    dailyTokens,
			ApprovedAt:         time.Now().UTC(),
		}
		if _, ierr := s.InstallModuleFromDir(outDir, grant); ierr != nil {
			return appbuilder.ExportModuleResult{}, fmt.Errorf("install promoted module %s: %w", res.ModuleID, ierr)
		}
		s.onMain(func() {
			s.toast(s.tr("已固化并加入顶部模组列表：", "Promoted & added to Modules menu: ") + bundle.Title)
			s.invalidate()
		})
	}
	return res, nil
}

func (s *Shell) handleBuilderAgentRequest(ev appbuilder.AgentRequestEvent) {
	if s == nil || s.quitting {
		return
	}
	var imgs []agent.ImageAttachment
	for i, imgPath := range ev.ImagePaths {
		if raw, err := os.ReadFile(imgPath); err == nil && len(raw) > 0 {
			imgs = append(imgs, agent.ImageAttachment{
				Data:     base64.StdEncoding.EncodeToString(raw),
				MimeType: "image/png",
				Label:    fmt.Sprintf("builder-annotation-%d.png", i+1),
			})
		}
	}
	s.onMain(func() {
		targetSess := strings.TrimSpace(ev.SessionID)
		if targetSess != "" && targetSess != s.activeSessID() {
			if s.sessionByID(targetSess) != nil {
				s.switchSession(targetSess)
			}
		}
		if ev.Deliver != "send" {
			s.setChatInput(ev.Prompt)
			s.toast(s.tr("已将微应用协作请求填入输入框", "Drafted micro-app request in composer"))
			s.invalidate()
			return
		}
		s.toast(s.tr("收到微应用协作回执", "Received micro-app feedback"))
		s.dispatchUserMessageWithImages(ev.Prompt, "artifact-builder", false, imgs)
	})
}

func (s *Shell) destroyAllBuilderWebViews() {
	if s == nil {
		return
	}
	builderStateMu.Lock()
	st := builderStates[s]
	builderStateMu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	if len(st.webviews) == 0 && len(st.onWinClose) == 0 {
		st.mu.Unlock()
		return
	}
	wvs := make([]*mygo.WebView, 0, len(st.webviews))
	for k, wv := range st.webviews {
		delete(st.webviews, k)
		delete(st.webviewRevIDs, k)
		if wv != nil {
			wvs = append(wvs, wv)
		}
	}
	offs := make([]func(), 0, len(st.onWinClose))
	for w, off := range st.onWinClose {
		delete(st.onWinClose, w)
		if off != nil {
			offs = append(offs, off)
		}
	}
	st.mu.Unlock()
	for _, off := range offs {
		off()
	}
	for _, wv := range wvs {
		if !wv.IsDestroyed() {
			wv.Destroy()
		}
	}
}

func (s *Shell) closeArtifactBuilder() {
	if s == nil {
		return
	}
	builderStateMu.Lock()
	st := builderStates[s]
	delete(builderStates, s)
	builderStateMu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	srv := st.srv
	st.srv = nil
	ownArt := st.ownArtSvc
	st.ownArtSvc = nil
	wvs := make([]*mygo.WebView, 0, len(st.webviews))
	for k, wv := range st.webviews {
		delete(st.webviews, k)
		delete(st.webviewRevIDs, k)
		if wv != nil {
			wvs = append(wvs, wv)
		}
	}
	offs := make([]func(), 0, len(st.onWinClose))
	for w, off := range st.onWinClose {
		delete(st.onWinClose, w)
		if off != nil {
			offs = append(offs, off)
		}
	}
	st.mu.Unlock()
	for _, off := range offs {
		off()
	}
	for _, wv := range wvs {
		if !wv.IsDestroyed() {
			wv.Destroy()
		}
	}
	if srv != nil {
		_ = srv.Close()
	}
	if ownArt != nil {
		_ = ownArt.Close()
	}
}

// OnBuilderAppOpened focuses Workbench's right split pane on a newly created,
// updated, or opened Builder micro-app.
func (s *Shell) OnBuilderAppOpened(sessionID string, res appbuilder.OpenAppResult) {
	if !s.isArtifactBuilderEnabled() || strings.TrimSpace(res.ArtifactID) == "" {
		return
	}
	sid := strings.TrimSpace(sessionID)
	st := s.builderState()
	st.mu.Lock()
	if sid != "" {
		st.selectedID[sid] = res.ArtifactID
		st.preferBuilder[sid] = true
	}
	st.boardAppID = res.ArtifactID
	// Reload live WebViews bound to this artifact when a new revision arrives
	var reloadWVs []*mygo.WebView
	for k, wv := range st.webviews {
		if k.artifactID == res.ArtifactID && wv != nil && !wv.IsDestroyed() {
			if st.webviewRevIDs[k] != res.RevisionID {
				st.webviewRevIDs[k] = res.RevisionID
				reloadWVs = append(reloadWVs, wv)
			}
		}
	}
	st.mu.Unlock()

	if sid != "" {
		s.SetStudioPreference(sid, false)
		s.SetStrictOfficePreference(sid, false)
	}

	s.onMain(func() {
		for _, wv := range reloadWVs {
			if !wv.IsDestroyed() {
				wv.Page().LoadURL(res.ViewURL + "?host=native")
			}
		}
		if sid == "" || sid == s.activeSessID() {
			if s.isWorkbenchSessionActive() {
				s.console.wbRightTab = "preview"
			}
			s.invalidateRight()
			s.invalidate()
		}
	})
}

func (s *Shell) SetBuilderPreference(sessionID string, prefer bool) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	st := s.builderState()
	st.mu.Lock()
	st.preferBuilder[strings.TrimSpace(sessionID)] = prefer
	st.mu.Unlock()
}

// sessionProvenanceInfo resolves a human-readable conversation title for an artifact's originating SessionID.
func (s *Shell) sessionProvenanceInfo(sessionID string) (title string, exists bool) {
	if s == nil {
		return "", false
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return "", false
	}
	if rec := s.sessionByID(sid); rec != nil {
		t := strings.TrimSpace(rec.Title)
		if t == "" {
			if rec.ID == mainSessionID {
				t = s.tr("主工作区", "Main Workspace")
			} else {
				t = rec.ID
			}
		}
		return t, true
	}
	return "", false
}

// jumpToOriginSessionOrCreate switches Board/Chat view directly to sessionID if it still exists,
// or creates a dedicated new chat session titled fallbackTitle and invokes onCreated(newSessionID).
func (s *Shell) jumpToOriginSessionOrCreate(sessionID, fallbackTitle, draftHint string, onCreated func(newSessID string)) {
	if s == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid != "" && s.sessionByID(sid) != nil {
		s.switchSession(sid)
		s.console.open = true
		s.consoleSwitchView(cViewChat)
		if strings.TrimSpace(draftHint) != "" && strings.TrimSpace(s.strSig("chat:input", &s.chat.input).Peek()) == "" {
			s.setChatInput(draftHint)
		}
		s.invalidate()
		return
	}
	s.startSideChat(fallbackTitle, "")
	newSID := s.activeSessID()
	if onCreated != nil && newSID != "" {
		onCreated(newSID)
	}
	s.console.open = true
	s.consoleSwitchView(cViewChat)
	if strings.TrimSpace(draftHint) != "" {
		s.setChatInput(draftHint)
	}
	s.invalidate()
}

func formatArtifactShortTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	loc := t.Local()
	now := time.Now().Local()
	if loc.Year() == now.Year() && loc.YearDay() == now.YearDay() {
		return "今天 " + loc.Format("15:04")
	}
	return loc.Format("01-02 15:04")
}

func (s *Shell) activeBuilderAppForWorkbench() (appbuilder.OpenAppResult, []appbuilder.OpenAppResult, bool) {
	if !s.isArtifactBuilderEnabled() {
		s.destroyAllBuilderWebViews()
		return appbuilder.OpenAppResult{}, nil, false
	}
	sid := s.activeSessID()
	st := s.builderState()
	st.mu.Lock()
	selID := st.selectedID[sid]
	prefer := st.preferBuilder[sid]
	st.mu.Unlock()
	if !prefer || selID == "" {
		return appbuilder.OpenAppResult{}, nil, false
	}
	srv := s.ArtifactBuilderServer()
	if srv == nil {
		return appbuilder.OpenAppResult{}, nil, false
	}
	res, ok := srv.GetOpen(selID)
	if !ok {
		opened, err := srv.Open(context.Background(), selID, "")
		if err != nil {
			return appbuilder.OpenAppResult{}, nil, false
		}
		res = opened
	}
	// Scope Workbench right split-pane strictly to micro-apps from this conversation (no cross-session pill leakage)
	var sessApps []appbuilder.OpenAppResult
	for _, item := range srv.ListOpen() {
		if (item.SessionID == sid && !item.IsEmbeddedChild) || item.ArtifactID == res.ArtifactID {
			sessApps = append(sessApps, item)
		}
	}
	if len(sessApps) == 0 {
		sessApps = []appbuilder.OpenAppResult{res}
	}
	return res, sessApps, true
}

func (s *Shell) builderWebViewFor(win *mygo.Window, slot string, res appbuilder.OpenAppResult) (*mygo.WebView, error) {
	if win == nil || !mygo.WebViewAvailable() {
		return nil, fmt.Errorf("webview unavailable")
	}
	nativeURL := res.ViewURL + "?host=native"
	key := builderWebViewKey{win: win, slot: slot, artifactID: res.ArtifactID}
	st := s.builderState()
	st.mu.Lock()
	if existing := st.webviews[key]; existing != nil && !existing.IsDestroyed() {
		prevRev := st.webviewRevIDs[key]
		st.webviewRevIDs[key] = res.RevisionID
		st.mu.Unlock()
		if prevRev != "" && prevRev != res.RevisionID {
			existing.Page().LoadURL(nativeURL)
		}
		return existing, nil
	}
	st.mu.Unlock()

	bg := oabridge.StudioBackgroundForSkin(theme.Skin())
	wv, err := win.NewWebView(mygo.WebViewOptions{
		URL:               nativeURL,
		BackgroundColor:   bg,
		ScrollToContainer: false,
	})
	if err != nil {
		return nil, err
	}
	st.mu.Lock()
	if prev := st.webviews[key]; prev != nil && prev != wv && !prev.IsDestroyed() {
		prev.Destroy()
	}
	st.webviews[key] = wv
	st.webviewRevIDs[key] = res.RevisionID
	if st.onWinClose[win] == nil {
		st.onWinClose[win] = win.OnClosed(func() {
			s.destroyWindowBuilderWebViews(win)
		})
	}
	st.mu.Unlock()
	return wv, nil
}

func (s *Shell) destroyWindowBuilderWebViews(win *mygo.Window) {
	st := s.builderState()
	st.mu.Lock()
	var dead []*mygo.WebView
	for k, wv := range st.webviews {
		if k.win == win {
			delete(st.webviews, k)
			delete(st.webviewRevIDs, k)
			if wv != nil {
				dead = append(dead, wv)
			}
		}
	}
	if off := st.onWinClose[win]; off != nil {
		delete(st.onWinClose, win)
		off()
	}
	st.mu.Unlock()
	for _, wv := range dead {
		if !wv.IsDestroyed() {
			wv.Destroy()
		}
	}
}

func (s *Shell) renderWorkbenchBuilderApp(res appbuilder.OpenAppResult, all []appbuilder.OpenAppResult) {
	s.renderBuilderSurface(s.activeSurfaceWindow(), s.activeSurfaceInstanceKey("wb.preview"), res, all)
}

// openBuilderApp selects an app on the page scope belongs to, "" for the list.
// A card keeps its own selection, so it never moves the Board's page.
func (s *Shell) openBuilderApp(sc spatialScope, artifactID string) {
	if sc.f != nil {
		sc.set("builder.item", artifactID)
		return
	}
	st := s.builderState()
	st.mu.Lock()
	if artifactID != "" {
		st.boardAppID = artifactID
	}
	st.boardDetailOpen = artifactID != ""
	st.boardGalleryForced = artifactID == ""
	st.mu.Unlock()
	s.invalidate()
}

// renderBuilderLiveView mounts the running app in win, without a toolbar.
func (s *Shell) renderBuilderLiveView(win *mygo.Window, slot string, res appbuilder.OpenAppResult, lanInfo appbuilder.LANShareStatus) {
	if wv, err := s.builderWebViewFor(win, slot, res); err == nil && wv != nil {
		ui.Watch(s.themeSig().Get, func(_, _ *ui.Theme) {
			if wv != nil && !wv.IsDestroyed() {
				mode := "light"
				if theme.IsDark() {
					mode = "dark"
				}
				wv.SetBackgroundColor(oabridge.StudioBackgroundForSkin(theme.Skin()))
				_, _ = mygo.EvalAs[any](wv.Page(), fmt.Sprintf(`window.__AGENTLITE_SET_SKIN__ && window.__AGENTLITE_SET_SKIN__(%q)`, mode))
			}
		})
		ui.WebView(wv).Key("ab-wv-"+slot+"-"+res.ArtifactID).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		)
		return
	}

	ui.Column().Key("ab-headless-"+res.ArtifactID).Style(
		style.Width(style.Fill), style.Grow(1), style.Padding(18), style.Gap(8),
	).Children(func() {
		ui.Text(fmt.Sprintf("%s (v%d · %s)", res.Title, res.RevisionNumber, res.DataSpaceID)).Style(
			style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink),
		)
		ui.Text(res.ViewURL).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3))
		if lanInfo.Enabled {
			ui.Text("LAN: " + lanInfo.URL).Style(
				style.Font(mono), style.FontSize(11.5), style.TextColor(theme.OkFg),
			)
		}
	})
}

func (s *Shell) renderBuilderSurface(win *mygo.Window, slot string, res appbuilder.OpenAppResult, all []appbuilder.OpenAppResult) {
	lk := curLook()
	srv := s.ArtifactBuilderServer()
	var lanInfo appbuilder.LANShareStatus
	if srv != nil {
		lanInfo, _ = srv.GetLANShare(res.ArtifactID)
	}
	// A torn-out card's slot carries its instance after the base name.
	isBoard := strings.HasPrefix(slot, "board.builder")
	sc := s.captureSpatialScope()

	ui.Column().Key("builder-surface-"+slot+"-"+res.ArtifactID).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Background(lk.Canvas),
	).Children(func() {
		if sc.compact {
			var back func()
			if isBoard {
				back = func() { s.openBuilderApp(sc, "") }
			}
			s.compactItemHeader("ab-compact-hd", s.tr("← 列表", "← List"), res.Title, back, nil, microAppSurfaceID(res))
			s.renderBuilderLiveView(win, slot, res, lanInfo)
			return
		}
		ui.Row().Key("builder-toolbar-"+res.ArtifactID).Style(
			style.Width(style.Fill), style.Padding(6, 10), style.Gap(6),
			style.Align(style.Center), style.Wrap(true), style.NoShrink(true),
			style.Background(theme.SurfaceLowest),
			style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
		).Children(func() {
			if isBoard {
				backLbl := fmt.Sprintf(s.tr("← 应用列表 (%d)", "← Apps (%d)"), len(all))
				ui.Box().Key("ab-back-gallery-"+res.ArtifactID).Role(ui.RoleButton).Label(backLbl).Style(
					style.Padding(4, 9), style.Radius(8), style.Background(theme.SurfaceContainer),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(backLbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink))
				}).OnClick(func() { s.openBuilderApp(sc, "") })
			}

			s.consolePill(fmt.Sprintf("微应用 v%d", res.RevisionNumber), lk.Identity.Container, lk.Identity.OnContainer)

			if isBoard || len(all) <= 1 {
				ui.Text(res.Title).Style(
					style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
					style.SingleLine(true), style.MinWidth(0),
				)
			} else {
				for _, item := range all {
					item := item
					active := item.ArtifactID == res.ArtifactID
					bg, fg := theme.SurfaceContainer, theme.Ink2
					if active {
						bg, fg = theme.RunBg, theme.RunFg
					}
					short := shortenStudioPillTitle(item.Title, 14)
					ui.Box().Key("ab-sw-"+item.ArtifactID).Role(ui.RoleButton).Label(item.Title).Style(
						style.Padding(3, 7), style.Radius(999), style.Background(bg),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Children(func() {
						ui.Text(short).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						s.OnBuilderAppOpened(s.activeSessID(), item)
					})
				}
			}

			if isBoard {
				sessTitle, hasSess := s.sessionProvenanceInfo(res.SessionID)
				provLabel := s.tr("💬 新对话迭代 ↗", "💬 Iterate in Chat ↗")
				if hasSess {
					provLabel = fmt.Sprintf(s.tr("💬 来源：%s ↗", "💬 From: %s ↗"), shortenStudioPillTitle(sessTitle, 16))
				}
				ui.Box().Key("ab-prov-"+res.ArtifactID).Role(ui.RoleButton).Label(provLabel).Style(
					style.Padding(3, 8), style.Radius(999), style.Background(theme.SurfaceLow),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(provLabel).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
				}).OnClick(func() {
					hint := ""
					if !hasSess {
						hint = fmt.Sprintf("请继续迭代微应用「%s」（artifact_id=%s）：", res.Title, res.ArtifactID)
					}
					s.jumpToOriginSessionOrCreate(res.SessionID, "迭代 · "+res.Title, hint, func(newSID string) {
						s.OnBuilderAppOpened(newSID, res)
					})
				})
			}

			ui.Spacer()

			if strings.HasPrefix(slot, "wb.preview") && s.hasTraditionalWorkbenchDoc(s.activeSessID()) {
				backText := s.tr("返回文件预览", "Back to File")
				ui.Box().Key("ab-back-file-"+res.ArtifactID).Role(ui.RoleButton).Label(backText).Style(
					style.Padding(3, 8), style.Radius(8), style.Background(theme.SurfaceContainer),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(backText).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2))
				}).OnClick(func() {
					s.SetBuilderPreference(s.activeSessID(), false)
					s.invalidateRight()
					s.invalidate()
				})
			}

			if srv != nil {
				lanBg, lanFg := theme.SurfaceContainer, theme.Ink2
				lanText := s.tr("内网协同", "LAN")
				if lanInfo.Enabled {
					lanBg, lanFg = theme.OkBg, theme.OkFg
					lanText = s.tr("内网 · 复制", "LAN · Copy")
				}
				ui.Box().Key("ab-lan-btn-"+res.ArtifactID).Role(ui.RoleButton).Label(lanText).Style(
					style.Padding(3, 8), style.Radius(8), style.Background(lanBg),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(lanText).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(lanFg))
				}).OnClick(func() {
					if !lanInfo.Enabled {
						u, err := srv.EnableLANShare(res.ArtifactID, true, "editor", false)
						if err != nil {
							s.toast(err.Error())
							return
						}
						_ = s.UI().CopyText(u)
						s.toast(s.tr("已开启微应用内网评审并复制链接：", "LAN review enabled & copied: ") + u)
					} else {
						_ = s.UI().CopyText(lanInfo.URL)
						s.toast(s.tr("已复制内网链接：", "Copied LAN URL: ") + lanInfo.URL)
					}
					s.invalidateRight()
					s.invalidate()
				})

				promText := s.tr("固化为模块", "Promote")
				ui.Box().Key("ab-promote-"+res.ArtifactID).Role(ui.RoleButton).Label(promText).Style(
					style.Padding(3, 8), style.Radius(8), style.Background(theme.SurfaceContainer),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(promText).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2))
				}).OnClick(func() {
					exported, err := srv.PromoteToModule(context.Background(), res.ArtifactID)
					if err != nil {
						s.toast(err.Error())
						return
					}
					s.toast(s.tr("已导出 .almod v3 模块：", "Exported .almod v3 module: ") + exported.ModuleID)
				})
			}

			openText := s.tr("↗ 大窗", "↗ Open")
			ui.Box().Key("ab-ext-open-"+res.ArtifactID).Role(ui.RoleButton).Label(openText).Style(
				style.Padding(3, 8), style.Radius(8), style.Background(theme.SurfaceContainer),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Children(func() {
				ui.Text(openText).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2))
			}).OnClick(func() {
				if !openSafeFeedURL(res.ViewURL) {
					_ = s.UI().CopyText(res.ViewURL)
					s.toast(s.tr("已复制微应用地址：", "Copied micro-app URL: ") + res.ViewURL)
				}
			})
		})

		s.renderBuilderLiveView(win, slot, res, lanInfo)
	})
}

func (s *Shell) renderArtifactBuilderBoardPage() {
	srv := s.ArtifactBuilderServer()
	if srv == nil {
		s.consolePage("c-mod-artifacts-builder-off", "Artifacts Builder",
			s.tr("模块当前未启用。", "Module is currently disabled."), nil, func() {})
		return
	}

	// Hydrate persisted app artifacts so existing apps appear immediately after app restart
	if persisted, err := srv.ListArtifacts("", "", ""); err == nil {
		for _, a := range persisted {
			if _, mounted := srv.GetOpen(a.ID); !mounted {
				_, _ = srv.Open(context.Background(), a.ID, "")
			}
		}
	}

	apps := srv.ListOpen()
	st := s.builderState()
	st.mu.Lock()
	selID := st.boardAppID
	detailOpen := st.boardDetailOpen
	galleryForced := st.boardGalleryForced
	filterMode := st.galleryFilter
	st.mu.Unlock()
	if filterMode == "" {
		filterMode = "all"
	}
	if selID == "" && len(apps) > 0 {
		selID = apps[0].ArtifactID
	}
	showDetail := len(apps) > 0 && !galleryForced && (detailOpen || len(apps) == 1)
	sc := s.captureSpatialScope()
	if own, ok := sc.local("builder.item"); ok {
		selID, showDetail = own, own != ""
	}
	if sc.compact {
		s.renderCompactBuilderPage(sc, apps, selID, showDetail, filterMode)
		return
	}

	lk := curLook()
	accent := s.consoleAccent()
	ui.Column().Key("ab-board-page").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Padding(12, 16, 14, 16), style.Gap(10), style.Background(lk.Canvas),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true), style.NoShrink(true)).Children(func() {
			ui.Text("Artifacts Builder").Style(
				style.Font(theme.Display), style.FontSize(lk.Type.Title),
				style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true),
			)
			s.consolePill(fmt.Sprintf(s.tr("%d 个微应用", "%d apps"), len(apps)), theme.SurfaceContainer, theme.Ink2)
			ui.Text("React 18 TSX · Three.js · Recharts · Reactive SQLite · .almod v3").Style(
				style.FontSize(12), style.TextColor(theme.Ink3), style.SingleLine(true),
			)
			ui.Spacer()
			s.consoleTintedBtn("ab-pg-pop", s.tr("弹出悬浮窗", "Pop out"), func() {
				if _, err := s.TearOutSurface("module:" + artifactBuilderModuleID + "/" + artifactBuilderPageID); err != nil {
					s.toast(s.tr("无法打开悬浮窗", "Could not open floating window"))
				}
			})
			s.consoleQuietBtn("ab-pg-back", s.tr("← 返回模块", "← Modules"), func() {
				s.openExtensionsTab("modules")
			})
		})

		if showDetail && selID != "" {
			if activeRes, ok := srv.GetOpen(selID); ok {
				ui.Box().Style(
					style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
					style.Radius(12), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Overflow(style.Clip),
				).Children(func() {
					s.renderBuilderSurface(s.activeSurfaceWindow(), s.activeSurfaceInstanceKey("board.builder"), activeRes, apps)
				})
				return
			}
		}

		if len(apps) == 0 {
			ui.Column().Style(style.Padding(32), style.Gap(10)).Children(func() {
				ui.Text(s.tr("尚无已构建的交互微应用", "No Builder micro-apps yet")).Style(
					style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink),
				)
				ui.Text(s.tr("在对话中让 Agent 调用 artifact_builder 构建 React 18 + Three.js / Recharts / SQLite 全栈微应用，完成后可直接在此管理、局域网共享或一键固化进顶部模组列表。",
					"Ask the Agent to build a full-stack React 18 + SQLite micro-app via artifact_builder.")).Style(
					style.FontSize(12.5), style.TextColor(theme.Ink2),
				)
			})
			return
		}

		// Search & Filter Bar
		ui.Row().Key("ab-gallery-filter-bar").Style(
			style.Width(style.Fill), style.Gap(8), style.Align(style.Center), style.Wrap(true), style.NoShrink(true),
		).Children(func() {
			s.bindInput("ab:gallery:q", &st.galleryQuery, func(string) { s.invalidate() }).
				Placeholder(s.tr("搜索微应用名称、App ID 或来源会话…", "Search micro-apps or origin session…")).
				Key("ab-gallery-search").Style(style.Width(280), s.consoleInputStyle())

			sgTabStrip("ab-gallery-filter", []sgTab{
				{ID: "all", Label: s.tr("全部", "All")},
				{ID: "primary", Label: s.tr("独立主应用", "Primary Apps")},
				{ID: "embedded", Label: s.tr("嵌套子微件", "Sub-Widgets")},
			}, filterMode, false, func(next string) {
				st.mu.Lock()
				st.galleryFilter = next
				st.mu.Unlock()
				s.invalidate()
			})
		})

		filtered := s.filterBuilderApps(apps, filterMode)

		ui.ScrollView().Key("ab-gallery-scroll").TrackScroll(s.consoleScrollState("ab:gallery")).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Padding(2, 2, 16, 2)).Children(func() {
				if len(filtered) == 0 {
					ui.Text(s.tr("没有匹配的微应用。", "No matching micro-apps.")).Style(
						style.FontSize(12.5), style.TextColor(theme.Ink3), style.Padding(18, 4),
					)
					return
				}
				for _, item := range filtered {
					item := item
					sessTitle, hasSess := s.sessionProvenanceInfo(item.SessionID)
					lanSt, _ := srv.GetLANShare(item.ArtifactID)
					openThis := func() { s.openBuilderApp(sc, item.ArtifactID) }

					ui.Row().Key("ab-card-"+item.ArtifactID).Style(
						style.Width(style.Fill), style.Padding(12, 14), style.Radius(12), style.Gap(12),
						style.Align(style.Center), style.Wrap(true),
						style.Background(theme.SurfaceLowest),
						style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Box().Style(
							style.Width(36), style.Height(36), style.Radius(10),
							style.Background(accent.Container), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
						).Children(func() {
							ui.Icon(lucide.Layers()).Style(style.FontSize(16), style.TextColor(accent.OnContainer))
						})

						ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(4)).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
								ui.Text(item.Title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
								s.consolePill(fmt.Sprintf("v%d", item.RevisionNumber), lk.Identity.Container, lk.Identity.OnContainer)
								if item.IsEmbeddedChild {
									s.consolePill(s.tr("嵌套子微件", "Embedded Widget"), theme.SurfaceContainer, theme.Ink2)
								}
								if lanSt.Enabled {
									s.consolePill(s.tr("内网协同中", "LAN Shared"), theme.OkBg, theme.OkFg)
								}
							})

							ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
								if hasSess {
									ui.Box().Key("ab-card-sess-"+item.ArtifactID).Role(ui.RoleButton).Style(
										style.Padding(2, 7), style.Radius(999), style.Background(theme.SurfaceLow),
										style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
									).Children(func() {
										ui.Text(fmt.Sprintf(s.tr("💬 来源会话：%s ↗", "💬 Session: %s ↗"), sessTitle)).Style(
											style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2),
										)
									}).OnClick(func() {
										s.OnBuilderAppOpened(item.SessionID, item)
										s.jumpToOriginSessionOrCreate(item.SessionID, item.Title, "", nil)
									})
								} else {
									ui.Text(s.tr("来源：独立微应用（未绑定会话）", "Origin: Standalone micro-app")).Style(
										style.FontSize(11.5), style.TextColor(theme.Ink3),
									)
								}
								if ts := formatArtifactShortTime(item.UpdatedAt); ts != "" {
									ui.Text(s.tr("更新于 ", "Updated ") + ts).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
								}
								ui.Text("DataSpace: "+shortenStudioPillTitle(item.DataSpaceID, 22)).Style(
									style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3),
								)
							})
						})

						ui.Row().Style(style.Align(style.Center), style.Gap(6), style.NoShrink(true)).Children(func() {
							s.consolePrimaryBtn("ab-card-open-"+item.ArtifactID, s.tr("打开运行", "Open"), openThis)
							s.consoleQuietBtn("ab-card-chat-"+item.ArtifactID, s.tr("去对话迭代", "Iterate in Chat"), func() {
								hint := ""
								if !hasSess {
									hint = fmt.Sprintf("请继续迭代微应用「%s」（artifact_id=%s）：", item.Title, item.ArtifactID)
								} else {
									s.OnBuilderAppOpened(item.SessionID, item)
								}
								s.jumpToOriginSessionOrCreate(item.SessionID, "迭代 · "+item.Title, hint, func(newSID string) {
									s.OnBuilderAppOpened(newSID, item)
								})
							})
							s.consoleQuietBtn("ab-card-prom-"+item.ArtifactID, s.tr("固化为模块", "Promote"), func() {
								if exported, err := srv.PromoteToModule(context.Background(), item.ArtifactID); err != nil {
									s.toast(err.Error())
								} else {
									s.toast(s.tr("已固化并加入顶部模组列表：", "Promoted to Modules menu: ") + exported.ModuleID)
								}
							})
							s.consoleQuietBtn("ab-card-del-"+item.ArtifactID, s.tr("删除", "Delete"), func() {
								for k, wv := range st.webviews {
									if k.artifactID == item.ArtifactID {
										delete(st.webviews, k)
										delete(st.webviewRevIDs, k)
										if wv != nil && !wv.IsDestroyed() {
											wv.Destroy()
										}
									}
								}
								if err := srv.DeleteArtifact(item.ArtifactID); err != nil {
									s.toast(err.Error())
									return
								}
								if st.boardAppID == item.ArtifactID {
									st.boardAppID = ""
									st.boardDetailOpen = false
								}
								s.toast(s.tr("已删除微应用：", "Deleted micro-app: ") + item.Title)
								s.invalidate()
							})
						})
					})
				}
			})
		})
	})
}

// filterBuilderApps applies the gallery's kind filter and search text.
func (s *Shell) filterBuilderApps(apps []appbuilder.OpenAppResult, filterMode string) []appbuilder.OpenAppResult {
	st := s.builderState()
	q := strings.ToLower(strings.TrimSpace(s.strSig("ab:gallery:q", &st.galleryQuery).Peek()))
	var filtered []appbuilder.OpenAppResult
	for _, item := range apps {
		if filterMode == "primary" && item.IsEmbeddedChild {
			continue
		}
		if filterMode == "embedded" && !item.IsEmbeddedChild {
			continue
		}
		sessTitle, _ := s.sessionProvenanceInfo(item.SessionID)
		if q != "" &&
			!strings.Contains(strings.ToLower(item.Title), q) &&
			!strings.Contains(strings.ToLower(item.AppID), q) &&
			!strings.Contains(strings.ToLower(sessTitle), q) {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered
}

// renderCompactBuilderPage is the page in a card narrower than 768px: the app
// list, or one app full-bleed.
func (s *Shell) renderCompactBuilderPage(sc spatialScope, apps []appbuilder.OpenAppResult, selID string, showDetail bool, filterMode string) {
	if showDetail {
		for _, res := range apps {
			if res.ArtifactID == selID {
				s.renderBuilderSurface(s.activeSurfaceWindow(), s.activeSurfaceInstanceKey("board.builder"), res, apps)
				return
			}
		}
	}
	st := s.builderState()
	ui.Column().Key("ab-compact-list").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0), style.Gap(8),
	).Children(func() {
		if len(apps) == 0 {
			emptyState(s.tr("还没有微应用。在对话中让 Agent 构建一个。", "No micro-apps yet. Ask the Agent to build one."))
			return
		}
		s.bindInput("ab:gallery:q", &st.galleryQuery, func(string) { s.invalidate() }).
			Placeholder(s.tr("搜索微应用…", "Search micro-apps…")).
			Key("ab-compact-search").Style(style.Width(style.Fill), style.NoShrink(true), s.consoleInputStyle())
		modes := []string{"all", "primary", "embedded"}
		active := 0
		for i, m := range modes {
			if m == filterMode {
				active = i
			}
		}
		s.consoleFilterChips("ab-compact-filter", []string{
			s.tr("全部", "All"), s.tr("独立主应用", "Primary Apps"), s.tr("嵌套子微件", "Sub-Widgets"),
		}, active, func(i int) {
			st.mu.Lock()
			st.galleryFilter = modes[i]
			st.mu.Unlock()
			s.invalidate()
		})
		filtered := s.filterBuilderApps(apps, filterMode)
		if len(filtered) == 0 {
			fine(s.tr("没有匹配的微应用。", "No matching micro-apps."))
			return
		}
		ui.ScrollView().Key("ab-compact-scroll").TrackScroll(s.consoleScrollState(sc.scrollKey("ab:compact"))).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Padding(0, 0, 12, 0)).Children(func() {
				for _, item := range filtered {
					item := item
					meta := fmt.Sprintf("v%d", item.RevisionNumber)
					if ts := formatArtifactShortTime(item.UpdatedAt); ts != "" {
						meta += " · " + ts
					}
					s.compactGalleryRow("ab-compact-"+item.ArtifactID, lucide.Layers(), item.Title, meta, microAppSurfaceID(item), func() {
						s.openBuilderApp(sc, item.ArtifactID)
					})
				}
			})
		})
	})
}

func (s *Shell) artifactBuilderModuleWithShell() AgentLiteModule {
	return AgentLiteModule{
		ID:            artifactBuilderModuleID,
		Name:          "Artifacts Builder",
		Version:       appbuilder.BuiltinModuleVersion,
		Author:        "Agent Lite Official",
		Seed:          "#2D6CDF",
		Description:   "100% 离线纯 Go 全栈微应用工坊：内置 Go esbuild 虚拟文件系统编译器、离线 React 18 / Three.js / Recharts / D3 / Mermaid / Twind / Lucide 运行时、隔离式响应式 SQLite DataSpace（乐观并发事务与实时 SSE onSnapshot）、开发检视壳层（源码 Diff / 图形化 DB 浏览器 / 数据血缘溯源 / 局域网协同批注）与一键固化为桌面 .almod v3 模块。",
		Enabled:       true,
		SkillName:     artifactBuilderModuleID,
		SkillMarkdown: appbuilder.BuiltinSkillMarkdown(),
		Actions: []ModuleActionSpec{
			{Name: "list", Description: "列出所有已构建与运行中的微应用", ReadOnly: true},
			{Name: "open", Description: "挂载并打开指定微应用", ParamsHint: `{"artifact_id":"..."}`},
			{Name: "share_lan", Description: "开启或关闭微应用局域网协同评审链接", ParamsHint: `{"artifact_id":"...","enabled":true,"role":"editor"}`},
			{Name: "promote_module", Description: "将微应用连同其 SQLite 数据一键固化为桌面 .almod v3 模块", ParamsHint: `{"artifact_id":"..."}`},
		},
		Pages: []ModulePageSpec{
			{
				ID:         artifactBuilderPageID,
				Title:      "Artifacts Builder",
				Subtitle:   "React 18 TSX · Three.js · Recharts · Reactive SQLite · .almod v3",
				Board:      true,
				FullBleed:  true,
				RenderPage: func(sh *Shell) { sh.renderArtifactBuilderBoardPage() },
			},
		},
		HandleAction: func(ctx context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
			return s.handleArtifactBuilderModuleAction(ctx, action, payload)
		},
	}
}

func (s *Shell) handleArtifactBuilderModuleAction(ctx context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
	if !s.isArtifactBuilderEnabled() {
		return ModuleActionResult{}, errors.New(mcpserver.ArtifactBuilderDisabledFallbackMessage)
	}
	srv := s.ArtifactBuilderServer()
	if srv == nil {
		return ModuleActionResult{}, errors.New("artifacts-builder runtime failed to initialize")
	}
	strArg := func(k string) string {
		v, _ := payload[k].(string)
		return strings.TrimSpace(v)
	}
	artID := strArg("artifact_id")

	switch strings.ToLower(strings.TrimSpace(action)) {
	case "list", "status":
		openApps := srv.ListOpen()
		arts, _ := srv.ListArtifacts("", "", "")
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("当前共有 %d 个已挂载微应用", len(openApps)),
			Data: map[string]any{
				"open":      openApps,
				"artifacts": arts,
			},
		}, nil

	case "open":
		res, err := srv.Open(ctx, artID, strArg("revision_id"))
		if err != nil {
			return ModuleActionResult{}, err
		}
		s.OnBuilderAppOpened(s.activeSessID(), res)
		return ModuleActionResult{OK: true, Message: res.ViewURL, Data: map[string]any{"app": res}}, nil

	case "share_lan":
		enabled := true
		if b, ok := payload["enabled"].(bool); ok {
			enabled = b
		}
		u, err := srv.EnableLANShare(artID, enabled, strArg("role"), false)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{OK: true, Message: u, Data: map[string]any{"lan_url": u, "enabled": enabled}}, nil

	case "promote_module":
		res, err := srv.PromoteToModule(ctx, artID)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{OK: true, Message: res.ModuleID, Data: map[string]any{"module": res}}, nil

	default:
		return ModuleActionResult{}, fmt.Errorf("unknown artifacts-builder action %q", action)
	}
}
