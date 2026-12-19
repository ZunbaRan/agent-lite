package shell

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/theme"
)

const (
	artifactStudioModuleID = oabridge.BuiltinModuleID
	artifactStudioPageID   = "studio"
)

func init() {
	registerBuiltinModuleInstaller(func(s *Shell) {
		s.RegisterModule(s.artifactStudioModuleWithShell())
	})
}

type studioWebViewKey struct {
	win  *mygo.Window
	slot string
	root string
}

type studioShellState struct {
	mu           sync.Mutex
	srv          *oabridge.Server
	lastSkin     string
	selectedRoot map[string]string // sessionID -> selected artifact root
	preferStudio map[string]bool   // sessionID -> prefer studio over traditional file preview
	webviews     map[studioWebViewKey]*mygo.WebView
	onWinClose   map[*mygo.Window]func()
	boardRoot    string // selected artifact root on the dedicated Board page
}

var (
	studioStateMu sync.Mutex
	studioStates  = map[*Shell]*studioShellState{}
)

func (s *Shell) studioState() *studioShellState {
	studioStateMu.Lock()
	defer studioStateMu.Unlock()
	st := studioStates[s]
	if st == nil {
		st = &studioShellState{
			selectedRoot: map[string]string{},
			preferStudio: map[string]bool{},
			webviews:     map[studioWebViewKey]*mygo.WebView{},
			onWinClose:   map[*mygo.Window]func(){},
		}
		studioStates[s] = st
	}
	return st
}

// ArtifactStudioServer returns the pure-Go oabridge runtime bound to this Shell's
// HostBroker and session wakeup router.
func (s *Shell) ArtifactStudioServer() *oabridge.Server {
	if s == nil {
		return nil
	}
	st := s.studioState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.srv != nil {
		return st.srv
	}
	skin := theme.Skin()
	srv := oabridge.NewServer(s.ModelBroker(), "", s.handleStudioWakeEvent)
	srv.SetHostSkin(skin)
	st.srv = srv
	st.lastSkin = skin
	return st.srv
}

func (s *Shell) closeArtifactStudio() {
	if s == nil {
		return
	}
	studioStateMu.Lock()
	st := studioStates[s]
	delete(studioStates, s)
	studioStateMu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	srv := st.srv
	st.srv = nil
	wvs := make([]*mygo.WebView, 0, len(st.webviews))
	for k, wv := range st.webviews {
		delete(st.webviews, k)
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
}

// OnStudioArtifactOpened is called when `artifact_studio` creates or opens an artifact
// inside a session so Workboard's right split pane focuses it immediately.
func (s *Shell) OnStudioArtifactOpened(sessionID string, res oabridge.OpenResult) {
	if s == nil || strings.TrimSpace(res.Root) == "" {
		return
	}
	st := s.studioState()
	st.mu.Lock()
	sid := strings.TrimSpace(sessionID)
	if sid != "" {
		st.selectedRoot[sid] = res.Root
		st.preferStudio[sid] = true
	}
	st.boardRoot = res.Root
	st.mu.Unlock()

	s.onMain(func() {
		if sid == "" || sid == s.activeSessID() {
			if s.isWorkbenchSessionActive() {
				s.console.wbRightTab = "preview"
			}
			s.invalidateRight()
			s.invalidate()
		}
	})
}

func (s *Shell) clearStudioPreferForSession(sessionID string) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	st := s.studioState()
	st.mu.Lock()
	st.preferStudio[sessionID] = false
	st.mu.Unlock()
}

func (s *Shell) wbSelectStudioArtifact(root string) {
	if s == nil || strings.TrimSpace(root) == "" {
		return
	}
	sid := s.activeSessID()
	res, err := s.ArtifactStudioServer().Open(oabridge.OpenRequest{
		Root:      root,
		SessionID: sid,
	})
	if err != nil {
		s.toast(err.Error())
		return
	}
	st := s.studioState()
	st.mu.Lock()
	if sid != "" {
		st.selectedRoot[sid] = res.Root
		st.preferStudio[sid] = true
	}
	st.boardRoot = res.Root
	st.mu.Unlock()
	s.console.wbRightTab = "preview"
	s.invalidateRight()
}

func (s *Shell) handleStudioWakeEvent(ev oabridge.WakeEvent) {
	if s == nil || s.quitting {
		return
	}
	var imgs []agent.ImageAttachment
	for i, imgPath := range ev.ImagePaths {
		if raw, err := os.ReadFile(imgPath); err == nil && len(raw) > 0 {
			imgs = append(imgs, agent.ImageAttachment{
				Data:     base64.StdEncoding.EncodeToString(raw),
				MimeType: "image/png",
				Label:    fmt.Sprintf("studio-annotation-%d.png", i+1),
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
		if ev.Deliver == "draft" {
			s.setChatInput(ev.Prompt)
			s.toast(s.tr("已将工坊评审意见填入输入框", "Drafted studio feedback in composer"))
			s.invalidate()
			return
		}
		s.toast(fmt.Sprintf(s.tr("收到工坊评审回执：%s", "Received studio review: %s"), ev.Title))
		s.dispatchUserMessageWithImages(ev.Prompt, "image-annotation", false, imgs)
	})
}

// workspaceStudioArtifacts discovers all studio artifacts in the active session's workspace.
func (s *Shell) workspaceStudioArtifacts() []oabridge.DetectedArtifact {
	if s == nil {
		return nil
	}
	rec := s.activeSession()
	if rec == nil {
		return nil
	}
	var dirs []string
	if bound := s.explicitBoundWorkDir(rec); bound != "" {
		dirs = append(dirs, bound)
	} else if wd := s.wbEffectiveWorkDir(rec); wd != "" && s.mem != nil && filepath.Clean(wd) != filepath.Clean(s.mem.Root()) {
		dirs = append(dirs, wd)
	}

	st := s.studioState()
	st.mu.Lock()
	sel := st.selectedRoot[rec.ID]
	st.mu.Unlock()

	var list []oabridge.DetectedArtifact
	seen := map[string]bool{}
	for _, d := range dirs {
		for _, item := range oabridge.ScanWorkspaceArtifacts(d) {
			if !seen[item.Root] {
				seen[item.Root] = true
				list = append(list, item)
			}
		}
	}
	if sel != "" && !seen[sel] {
		if typ := oabridge.DetectType(sel); typ != "" {
			seen[sel] = true
			list = append(list, oabridge.DetectedArtifact{
				Root:  sel,
				Type:  typ,
				Title: oabridge.ReadIndexTitle(sel, typ),
			})
		}
	}
	return list
}

func shortenStudioPillTitle(title string, maxRunes int) string {
	title = strings.TrimSpace(title)
	runes := []rune(title)
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return title
	}
	return string(runes[:maxRunes]) + "…"
}

func (s *Shell) activeStudioArtifactForWorkbench() (oabridge.OpenResult, []oabridge.DetectedArtifact, bool) {
	if s == nil {
		return oabridge.OpenResult{}, nil, false
	}
	if mod, ok := s.moduleRegistry().Lookup(artifactStudioModuleID); ok && !mod.Enabled {
		return oabridge.OpenResult{}, nil, false
	}
	sid := s.activeSessID()
	list := s.workspaceStudioArtifacts()
	if len(list) == 0 {
		return oabridge.OpenResult{}, nil, false
	}
	st := s.studioState()
	st.mu.Lock()
	sel := st.selectedRoot[sid]
	prefer := st.preferStudio[sid]
	st.mu.Unlock()

	hasTradDoc := s.artifactUI != nil && s.artifactUI.board != nil && s.artifactUI.board.doc != nil && s.artifactUI.board.doc.session == sid
	if hasTradDoc && !prefer {
		return oabridge.OpenResult{}, list, false
	}

	targetRoot := sel
	if targetRoot == "" || oabridge.DetectType(targetRoot) == "" {
		targetRoot = list[0].Root
	}
	res, err := s.ArtifactStudioServer().Open(oabridge.OpenRequest{
		Root:      targetRoot,
		SessionID: sid,
	})
	if err != nil {
		return oabridge.OpenResult{}, list, false
	}
	return res, list, true
}

func (s *Shell) hasActiveStudioArtifact() bool {
	_, _, ok := s.activeStudioArtifactForWorkbench()
	return ok
}

func (s *Shell) studioWebViewFor(win *mygo.Window, slot string, res oabridge.OpenResult) (*mygo.WebView, error) {
	if win == nil || !mygo.WebViewAvailable() {
		return nil, fmt.Errorf("webview unavailable")
	}
	key := studioWebViewKey{win: win, slot: slot, root: res.Root}
	st := s.studioState()
	st.mu.Lock()
	if existing := st.webviews[key]; existing != nil && !existing.IsDestroyed() {
		st.mu.Unlock()
		return existing, nil
	}
	st.mu.Unlock()

	skin := theme.Skin()
	s.ArtifactStudioServer().SetHostSkin(skin)
	bg := oabridge.StudioBackgroundForSkin(skin)
	wv, err := win.NewWebView(mygo.WebViewOptions{
		URL:               res.ViewURL,
		BackgroundColor:   bg,
		ScrollToContainer: false,
	})
	if err != nil {
		return nil, err
	}
	wv.Page().OnDOMReady(func() {
		curSkin := theme.Skin()
		rawSkin, _ := json.Marshal(curSkin)
		go func(p *mygo.Page, js string) {
			_, _ = p.Eval(js)
		}(wv.Page(), fmt.Sprintf(`typeof window.__AGENTLITE_SET_SKIN__ === "function" && window.__AGENTLITE_SET_SKIN__(%s)`, string(rawSkin)))
	})
	st.mu.Lock()
	if prev := st.webviews[key]; prev != nil && prev != wv && !prev.IsDestroyed() {
		prev.Destroy()
	}
	st.webviews[key] = wv
	if st.onWinClose[win] == nil {
		st.onWinClose[win] = win.OnClosed(func() {
			s.destroyWindowStudioWebViews(win)
		})
	}
	st.mu.Unlock()
	return wv, nil
}

func (s *Shell) destroyWindowStudioWebViews(win *mygo.Window) {
	st := s.studioState()
	st.mu.Lock()
	var dead []*mygo.WebView
	for k, wv := range st.webviews {
		if k.win == win {
			delete(st.webviews, k)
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

func (s *Shell) syncStudioWebViewThemes() {
	if s == nil {
		return
	}
	skin := theme.Skin()
	bg := oabridge.StudioBackgroundForSkin(skin)
	srv := s.ArtifactStudioServer()
	srv.SetHostSkin(skin)

	st := s.studioState()
	st.mu.Lock()
	if st.lastSkin == skin {
		st.mu.Unlock()
		return
	}
	st.lastSkin = skin
	var active []*mygo.WebView
	for _, wv := range st.webviews {
		if wv != nil && !wv.IsDestroyed() {
			active = append(active, wv)
		}
	}
	st.mu.Unlock()

	rawSkin, _ := json.Marshal(skin)
	script := fmt.Sprintf(`typeof window.__AGENTLITE_SET_SKIN__ === "function" && window.__AGENTLITE_SET_SKIN__(%s)`, string(rawSkin))
	for _, wv := range active {
		_ = wv.SetBackgroundColor(bg)
		go func(p *mygo.Page) {
			_, _ = p.Eval(script)
		}(wv.Page())
	}
}

// renderWorkbenchStudioArtifact renders the live Design & Office Studio editor
// directly inside Workboard's right split pane with switcher & LAN review controls.
func (s *Shell) renderWorkbenchStudioArtifact(res oabridge.OpenResult, all []oabridge.DetectedArtifact) {
	s.renderStudioSurface(s.console.win, "wb.preview", res, all)
}

func (s *Shell) renderStudioSurface(win *mygo.Window, slot string, res oabridge.OpenResult, all []oabridge.DetectedArtifact) {
	lk := curLook()
	srv := s.ArtifactStudioServer()
	lanInfo, _ := srv.GetLANShare(res.Root)

	ui.Column().Key("studio-surface-"+slot+"-"+res.ID).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Background(lk.Canvas),
	).Children(func() {
		// Compact Studio Header Toolbar (1–2 tidy rows without duplicate title or pill-order jumps)
		ui.Row().Key("studio-toolbar-"+res.ID).Style(
			style.Width(style.Fill), style.Padding(6, 10), style.Gap(6),
			style.Align(style.Center), style.Wrap(true), style.NoShrink(true),
			style.Background(theme.SurfaceLowest),
			style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
		).Children(func() {
			s.consolePill(oabridge.StudioTypeTitle(res.Type), lk.Identity.Container, lk.Identity.OnContainer)

			if len(all) <= 1 {
				ui.Text(res.Title).Style(
					style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink),
					style.SingleLine(true), style.MinWidth(0),
				)
			} else {
				// Multi-artifact switcher pills in stable directory order
				for _, item := range all {
					item := item
					active := item.Root == res.Root
					bg, fg := theme.SurfaceContainer, theme.Ink2
					if active {
						bg, fg = theme.RunBg, theme.RunFg
					}
					shortTitle := shortenStudioPillTitle(item.Title, 11)
					ui.Box().Key("studio-sw-"+filepath.Base(item.Root)).Role(ui.RoleButton).Label(item.Title).Style(
						style.Padding(3, 7), style.Radius(999), style.Background(bg),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Children(func() {
						ui.Text(shortTitle).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						s.wbSelectStudioArtifact(item.Root)
					})
				}
			}

			ui.Spacer()

			// LAN Intranet Review Toggle + Default `commenter` <-> `editor` Permission Switch
			lanBg, lanFg := theme.SurfaceContainer, theme.Ink2
			lanText := s.tr("内网评审", "LAN")
			lanAria := s.tr("内网评审", "LAN Review")
			if lanInfo.Enabled {
				lanBg, lanFg = theme.OkBg, theme.OkFg
				lanText = s.tr("内网 · 复制", "LAN · Copy")
				lanAria = s.tr("已开启内网评审 · 复制链接", "LAN On · Copy Link")
			}
			ui.Box().Key("studio-lan-btn-"+res.ID).Role(ui.RoleButton).Label(lanAria).Style(
				style.Padding(3, 8), style.Radius(8), style.Background(lanBg),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Children(func() {
				ui.Text(lanText).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(lanFg))
			}).OnClick(func() {
				if !lanInfo.Enabled {
					info, err := srv.SetLANShare(res.Root, true, oabridge.RoleCommenter, false)
					if err != nil {
						s.toast(err.Error())
						return
					}
					_ = s.UI().CopyText(info.URL)
					s.toast(s.tr("已开启内网评审（默认：仅批注与试玩）并复制链接：", "LAN review enabled (Comment & Play) & copied: ") + info.URL)
				} else {
					_ = s.UI().CopyText(lanInfo.URL)
					s.toast(s.tr("已复制内网评审链接：", "Copied LAN review URL: ") + lanInfo.URL)
				}
				s.invalidateRight()
				s.invalidate()
			})

			if lanInfo.Enabled {
				roleText := s.tr("仅批注", "Comment")
				roleAria := s.tr("权限：仅批注试玩", "Mode: Comment & Play")
				roleBg, roleFg := theme.SurfaceContainer, theme.Ink2
				if lanInfo.AllowEdit {
					roleText = s.tr("可改稿", "Co-Edit")
					roleAria = s.tr("权限：允许协同改稿", "Mode: Co-Edit")
					roleBg, roleFg = theme.WaitBg, theme.WaitFg
				}
				ui.Box().Key("studio-lan-role-"+res.ID).Role(ui.RoleButton).Label(roleAria).Style(
					style.Padding(3, 8), style.Radius(8), style.Background(roleBg),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(roleText).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(roleFg))
				}).OnClick(func() {
					nextRole := oabridge.RoleEditor
					msg := s.tr("已切换为「允许协同改稿」", "Switched LAN link to Allow Co-Editing")
					if lanInfo.AllowEdit {
						nextRole = oabridge.RoleCommenter
						msg = s.tr("已切回「仅批注与原型试玩」（保护源文件）", "Switched LAN link to Comment & Play only")
					}
					if _, err := srv.SetLANShare(res.Root, true, nextRole, false); err != nil {
						s.toast(err.Error())
						return
					}
					s.toast(msg)
					s.invalidateRight()
					s.invalidate()
				})

				ui.Box().Key("studio-lan-off-"+res.ID).Role(ui.RoleButton).Label(s.tr("关闭共享", "Stop LAN")).Style(
					style.Padding(3, 7), style.Radius(8), style.Background(theme.SurfaceContainer),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(s.tr("停用", "Stop")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				}).OnClick(func() {
					_, _ = srv.SetLANShare(res.Root, false, lanInfo.Role, false)
					s.toast(s.tr("已关闭内网评审链接", "Stopped LAN review sharing"))
					s.invalidateRight()
					s.invalidate()
				})
			}

			// Open in full browser window
			openText := s.tr("↗ 大窗", "↗ Open")
			openAria := s.tr("↗ 大窗打开", "↗ Full Window")
			ui.Box().Key("studio-ext-open-"+res.ID).Role(ui.RoleButton).Label(openAria).Style(
				style.Padding(3, 8), style.Radius(8), style.Background(theme.SurfaceContainer),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Children(func() {
				ui.Text(openText).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2))
			}).OnClick(func() {
				if !openSafeFeedURL(res.ViewURL) {
					_ = s.UI().CopyText(res.ViewURL)
					s.toast(s.tr("已复制本地编辑器地址：", "Copied local editor URL: ") + res.ViewURL)
				}
			})
		})

		// Live Embedded WebView (or deterministic headless card in unit tests)
		if wv, err := s.studioWebViewFor(win, slot, res); err == nil && wv != nil {
			ui.Watch(s.themeSig().Get, func(_, _ *ui.Theme) { s.syncStudioWebViewThemes() })
			ui.WebView(wv).Key("studio-wv-"+slot+"-"+res.ID).Style(
				style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
			)
			return
		}

		ui.Column().Key("studio-headless-"+res.ID).Style(
			style.Width(style.Fill), style.Grow(1), style.Padding(18), style.Gap(8),
		).Children(func() {
			ui.Text(res.Title + " (" + oabridge.StudioTypeTitle(res.Type) + ")").Style(
				style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink),
			)
			ui.Text(res.Root).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink2))
			ui.Text(res.ViewURL).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3))
			if lanInfo.Enabled {
				ui.Text("LAN: " + lanInfo.URL + " (" + lanInfo.Role + ")").Style(
					style.Font(mono), style.FontSize(11.5), style.TextColor(theme.OkFg),
				)
			}
		})
	})
}

// ---------- Built-in Pre-installed Module Definition ----------

func (s *Shell) artifactStudioModuleWithShell() AgentLiteModule {
	skillMD := ""
	if files, err := oabridge.BuiltinModuleFiles(); err == nil {
		skillMD = string(files["SKILL.md"])
	}
	return AgentLiteModule{
		ID:            artifactStudioModuleID,
		Name:          "设计与办公工坊",
		Version:       oabridge.BuiltinModuleVersion,
		Author:        "Agent Lite Official",
		Seed:          "#C96442",
		Description:   "纯 Go 零 Node 内置工坊：覆盖 Design 无限画布 (.dc.html)、Design System 设计系统、Slides 演示文稿、Sheets 多表公式工作簿、Whiteboard 无限白板与 Verify 设计/实现双栏验收器，支持圈点红批与内网评审。",
		Enabled:       true,
		SkillName:     artifactStudioModuleID,
		SkillMarkdown: skillMD,
		Actions: []ModuleActionSpec{
			{Name: "list", Description: "列出当前已打开与工作区内的所有设计与办公工坊产物", ReadOnly: true},
			{Name: "create", Description: "新建一套工坊产物（type: design|design-system|slides|sheets|whiteboard|verify）", ParamsHint: `{"type":"design","title":"结账流程改版"}`},
			{Name: "share_lan", Description: "开启或切换局域网内网评审链接权限（role: commenter|editor|viewer）", ParamsHint: `{"root":"...","enabled":true,"role":"commenter"}`},
		},
		Pages: []ModulePageSpec{
			{
				ID:         artifactStudioPageID,
				Title:      "设计与办公工坊",
				Subtitle:   "Design · Design System · Slides · Sheets · Whiteboard · Verify",
				Board:      true,
				RenderPage: func(sh *Shell) { sh.renderArtifactStudioBoardPage() },
			},
		},
		HandleAction: func(_ context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
			return s.handleArtifactStudioModuleAction(action, payload)
		},
	}
}

func (s *Shell) handleArtifactStudioModuleAction(action string, payload map[string]any) (ModuleActionResult, error) {
	srv := s.ArtifactStudioServer()
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "list", "status":
		openList := srv.ListOpen()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("当前共有 %d 个活跃工坊产物", len(openList)),
			Data:    map[string]any{"open": openList},
		}, nil
	case "create":
		typ, _ := payload["type"].(string)
		title, _ := payload["title"].(string)
		root, _ := payload["root"].(string)
		if strings.TrimSpace(root) == "" {
			base := s.defaultPTYWorkDir()
			if base == "" && s.mem != nil {
				base = filepath.Join(s.mem.Root(), "workspace")
			}
			if strings.TrimSpace(title) == "" {
				title = oabridge.StudioTypeTitle(typ)
			}
			root = filepath.Join(base, typ+"-studio")
		}
		res, err := srv.Open(oabridge.OpenRequest{
			Root:      root,
			Type:      typ,
			Title:     title,
			SessionID: s.activeSessID(),
			Create:    true,
		})
		if err != nil {
			return ModuleActionResult{}, err
		}
		s.OnStudioArtifactOpened(s.activeSessID(), res)
		return ModuleActionResult{
			OK:      true,
			Message: "已创建并打开 " + res.Title,
			Data:    map[string]any{"artifact": res},
		}, nil
	case "share_lan":
		root, _ := payload["root"].(string)
		role, _ := payload["role"].(string)
		enabled := true
		if b, ok := payload["enabled"].(bool); ok {
			enabled = b
		}
		info, err := srv.SetLANShare(root, enabled, role, false)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{
			OK:      true,
			Message: info.URL,
			Data:    map[string]any{"lan": info},
		}, nil
	default:
		return ModuleActionResult{}, fmt.Errorf("unknown artifact-studio action %q", action)
	}
}

func (s *Shell) renderArtifactStudioBoardPage() {
	lk := curLook()
	srv := s.ArtifactStudioServer()
	openList := srv.ListOpen()
	wsList := s.workspaceStudioArtifacts()

	st := s.studioState()
	st.mu.Lock()
	selRoot := st.boardRoot
	st.mu.Unlock()
	if selRoot == "" && len(openList) > 0 {
		selRoot = openList[0].Root
	} else if selRoot == "" && len(wsList) > 0 {
		selRoot = wsList[0].Root
	}

	ui.Column().Key("studio-board-page").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Padding(14, 16), style.Gap(12), style.Background(lk.Canvas),
	).Children(func() {
		// Quick create bar for all 6 studio types
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true), style.NoShrink(true)).Children(func() {
			ui.Text(s.tr("新建工坊产物：", "New Studio Artifact:")).Style(
				style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2),
			)
			types := []struct {
				slug  string
				label string
			}{
				{oabridge.TypeDesign, "+ Design 画布"},
				{oabridge.TypeDesignSystem, "+ Design System"},
				{oabridge.TypeSlides, "+ Slides 演示"},
				{oabridge.TypeSheets, "+ Sheets 表格"},
				{oabridge.TypeWhiteboard, "+ Whiteboard 白板"},
				{oabridge.TypeVerify, "+ Verify 验收"},
			}
			for _, t := range types {
				t := t
				s.consoleTintedBtn("studio-new-"+t.slug, t.label, func() {
					base := s.defaultPTYWorkDir()
					if base == "" && s.mem != nil {
						base = filepath.Join(s.mem.Root(), "workspace")
					}
					folder := filepath.Join(base, fmt.Sprintf("%s-%d", t.slug, len(openList)+1))
					res, err := srv.Open(oabridge.OpenRequest{
						Root:      folder,
						Type:      t.slug,
						Title:     oabridge.StudioTypeTitle(t.slug),
						SessionID: s.activeSessID(),
						Create:    true,
					})
					if err != nil {
						s.toast(err.Error())
						return
					}
					st.mu.Lock()
					st.boardRoot = res.Root
					st.mu.Unlock()
					s.invalidate()
				})
			}
		})

		if selRoot != "" {
			if res, err := srv.Open(oabridge.OpenRequest{Root: selRoot, SessionID: s.activeSessID()}); err == nil {
				var all []oabridge.DetectedArtifact
				seen := map[string]bool{}
				for _, o := range openList {
					seen[o.Root] = true
					all = append(all, oabridge.DetectedArtifact{Root: o.Root, Type: o.Type, Title: o.Title})
				}
				for _, w := range wsList {
					if !seen[w.Root] {
						seen[w.Root] = true
						all = append(all, w)
					}
				}
				ui.Box().Style(
					style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
					style.Radius(12), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Overflow(style.Clip),
				).Children(func() {
					s.renderStudioSurface(s.console.win, "board.page", res, all)
				})
				return
			}
		}

		emptyState(s.tr("点击上方按钮，或在对话中让 Agent 创建 Design / Slides / Sheets / Whiteboard / Verify 产物。", "Click a button above or ask the Agent to create a Design, Slides, Sheets, Whiteboard, or Verify artifact."))
	})
}
