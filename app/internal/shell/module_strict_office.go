package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/mcpserver"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/modules/strictoffice"
	"agentlite/internal/theme"
)

const (
	strictOfficeModuleID = strictoffice.ModuleID
	strictOfficePageID   = "office"
)

func init() {
	registerInstalledModuleEnhancer(strictOfficeModuleID, func(s *Shell, mod *AgentLiteModule) {
		mod.HandleAction = func(_ context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
			return s.handleStrictOfficeModuleAction(action, payload)
		}
		for i := range mod.Pages {
			if mod.Pages[i].ID == strictOfficePageID || i == 0 {
				mod.Pages[i].RenderPage = func(sh *Shell) {
					sh.renderStrictOfficeBoardPage()
				}
			}
		}
	})
}

type strictOfficeWebViewKey struct {
	win    *mygo.Window
	slot   string
	fileID string
}

type strictOfficeShellState struct {
	mu           sync.Mutex
	srv          *strictoffice.Server
	selectedID   map[string]string // sessionID -> fileID
	preferStrict map[string]bool   // sessionID -> prefer strict-office over traditional preview
	webviews     map[strictOfficeWebViewKey]*mygo.WebView
	onWinClose   map[*mygo.Window]func()
	boardFileID  string
}

var (
	strictOfficeStateMu sync.Mutex
	strictOfficeStates  = map[*Shell]*strictOfficeShellState{}
)

func (s *Shell) strictOfficeState() *strictOfficeShellState {
	strictOfficeStateMu.Lock()
	defer strictOfficeStateMu.Unlock()
	st := strictOfficeStates[s]
	if st == nil {
		st = &strictOfficeShellState{
			selectedID:   map[string]string{},
			preferStrict: map[string]bool{},
			webviews:     map[strictOfficeWebViewKey]*mygo.WebView{},
			onWinClose:   map[*mygo.Window]func(){},
		}
		strictOfficeStates[s] = st
	}
	return st
}

func (s *Shell) isStrictOfficeEnabled() bool {
	if s == nil {
		return false
	}
	mod, ok := s.moduleRegistry().Lookup(strictOfficeModuleID)
	return ok && mod.Enabled
}

// IsStrictOfficeEnabled implements mcpserver.StrictOfficeEnableChecker.
func (s *Shell) IsStrictOfficeEnabled() bool {
	return s.isStrictOfficeEnabled()
}

func isStrictOfficeArtifactKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "docx", "xlsx", "pptx", "pdf":
		return true
	default:
		return false
	}
}

func (s *Shell) strictOfficeDistCandidates() []string {
	var out []string
	if s == nil {
		return out
	}
	if mod, ok := s.moduleRegistry().Lookup(strictOfficeModuleID); ok && strings.TrimSpace(mod.SourcePath) != "" {
		out = append(out, filepath.Join(mod.SourcePath, "web", "office-dist"), mod.SourcePath)
	}
	if md := s.modulesDir(); md != "" {
		out = append(out, filepath.Join(md, strictOfficeModuleID, "current", "web", "office-dist"), filepath.Join(md, strictOfficeModuleID, "web", "office-dist"))
	}
	return out
}

// StrictOfficeServer returns the lazily initialized in-process Strict-Office runtime
// when the optional `strict-office` module is installed and enabled (returns nil otherwise).
func (s *Shell) StrictOfficeServer() *strictoffice.Server {
	if s == nil || !s.isStrictOfficeEnabled() {
		return nil
	}
	cands := s.strictOfficeDistCandidates()
	st := s.strictOfficeState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.srv != nil {
		st.srv.SetOfficeDist(cands...)
		return st.srv
	}
	wsRoot := filepath.Join(s.modulesDataRoot(), strictOfficeModuleID)
	if strings.TrimSpace(s.modulesDataRoot()) == "" {
		wsRoot = filepath.Join(os.TempDir(), "agent-lite-strict-office")
	}
	dist := strictoffice.ResolveOfficeDist(cands...)
	srv, err := strictoffice.NewServer(wsRoot, dist, s.handleStudioWakeEvent)
	if err != nil {
		return nil
	}
	st.srv = srv
	return srv
}

func (s *Shell) destroyAllStrictOfficeWebViews() {
	if s == nil {
		return
	}
	strictOfficeStateMu.Lock()
	st := strictOfficeStates[s]
	strictOfficeStateMu.Unlock()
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

func (s *Shell) closeStrictOffice() {
	if s == nil {
		return
	}
	strictOfficeStateMu.Lock()
	st := strictOfficeStates[s]
	delete(strictOfficeStates, s)
	strictOfficeStateMu.Unlock()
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

// OnStrictOfficeOpened focuses Workbench's right split pane on a newly opened/created
// strict-office document.
func (s *Shell) OnStrictOfficeOpened(sessionID string, res strictoffice.OpenFileResult) {
	if !s.isStrictOfficeEnabled() || strings.TrimSpace(res.ID) == "" {
		return
	}
	sid := strings.TrimSpace(sessionID)
	st := s.strictOfficeState()
	st.mu.Lock()
	if sid != "" {
		st.selectedID[sid] = res.ID
		st.preferStrict[sid] = true
	}
	st.boardFileID = res.ID
	st.mu.Unlock()

	if sid != "" {
		s.SetStudioPreference(sid, false)
		s.SetBuilderPreference(sid, false)
	}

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

func (s *Shell) SetStrictOfficePreference(sessionID string, prefer bool) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	st := s.strictOfficeState()
	st.mu.Lock()
	st.preferStrict[strings.TrimSpace(sessionID)] = prefer
	st.mu.Unlock()
}

func (s *Shell) activeStrictOfficeForWorkbench() (strictoffice.OpenFileResult, []strictoffice.OpenFileResult, bool) {
	if !s.isStrictOfficeEnabled() {
		s.destroyAllStrictOfficeWebViews()
		return strictoffice.OpenFileResult{}, nil, false
	}
	sid := s.activeSessID()
	st := s.strictOfficeState()
	st.mu.Lock()
	selID := st.selectedID[sid]
	prefer := st.preferStrict[sid]
	st.mu.Unlock()
	if !prefer || selID == "" {
		return strictoffice.OpenFileResult{}, nil, false
	}
	srv := s.StrictOfficeServer()
	if srv == nil {
		return strictoffice.OpenFileResult{}, nil, false
	}
	res, ok := srv.GetFile(selID)
	if !ok {
		return strictoffice.OpenFileResult{}, nil, false
	}
	return res, srv.ListFiles(), true
}

func (s *Shell) openDocInStrictOffice(d *artifactDocState) error {
	if s == nil || d == nil {
		return errors.New("artifact document unavailable")
	}
	if !s.isStrictOfficeEnabled() {
		return errors.New(mcpserver.StrictOfficeDisabledFallbackMessage)
	}
	srv := s.StrictOfficeServer()
	if srv == nil {
		return errors.New("strict-office runtime failed to start")
	}
	sid := strings.TrimSpace(d.session)
	if sid == "" {
		sid = s.activeSessID()
	}
	targetPath := strings.TrimSpace(d.meta.WorkingPath)
	if targetPath == "" && strings.TrimSpace(d.root) != "" && strings.TrimSpace(d.relative) != "" {
		cand := filepath.Join(d.root, d.relative)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			targetPath = cand
		}
	}
	if targetPath == "" || func() bool { _, err := os.Stat(targetPath); return err != nil }() {
		baseDir := s.studioBaseWorkDirForDoc(sid, d)
		if err := os.MkdirAll(baseDir, 0o755); err != nil {
			return err
		}
		name := strings.TrimSpace(d.meta.Title)
		if name == "" && d.relative != "" {
			name = filepath.Base(d.relative)
		}
		if name == "" {
			name = "document"
		}
		ext := "." + strings.ToLower(strings.TrimSpace(d.kind))
		if !strings.HasSuffix(strings.ToLower(name), ext) {
			name += ext
		}
		targetPath = filepath.Join(baseDir, filepath.Base(name))
		x := d.current()
		if len(x.raw) > 0 {
			if err := os.WriteFile(targetPath, x.raw, 0o644); err != nil {
				return err
			}
		}
	}
	res, err := srv.OpenFile(strictoffice.OpenFileRequest{
		Path:      targetPath,
		WorkDir:   filepath.Dir(targetPath),
		SessionID: sid,
		Author:    "Agent Lite",
	})
	if err != nil {
		return err
	}
	s.OnStrictOfficeOpened(sid, res)
	return nil
}

func (s *Shell) strictOfficeWebViewFor(win *mygo.Window, slot string, res strictoffice.OpenFileResult) (*mygo.WebView, error) {
	if win == nil || !mygo.WebViewAvailable() {
		return nil, fmt.Errorf("webview unavailable")
	}
	key := strictOfficeWebViewKey{win: win, slot: slot, fileID: res.ID}
	st := s.strictOfficeState()
	st.mu.Lock()
	if existing := st.webviews[key]; existing != nil && !existing.IsDestroyed() {
		st.mu.Unlock()
		return existing, nil
	}
	st.mu.Unlock()

	bg := oabridge.StudioBackgroundForSkin(theme.Skin())
	wv, err := win.NewWebView(mygo.WebViewOptions{
		URL:               res.ViewURL,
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
	if st.onWinClose[win] == nil {
		st.onWinClose[win] = win.OnClosed(func() {
			s.destroyWindowStrictOfficeWebViews(win)
		})
	}
	st.mu.Unlock()
	return wv, nil
}

func (s *Shell) destroyWindowStrictOfficeWebViews(win *mygo.Window) {
	st := s.strictOfficeState()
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

func (s *Shell) renderWorkbenchStrictOffice(res strictoffice.OpenFileResult, all []strictoffice.OpenFileResult) {
	s.renderStrictOfficeSurface(s.console.win, "wb.preview", res, all)
}

func (s *Shell) renderStrictOfficeSurface(win *mygo.Window, slot string, res strictoffice.OpenFileResult, all []strictoffice.OpenFileResult) {
	lk := curLook()
	srv := s.StrictOfficeServer()
	var lanInfo strictoffice.LANShareInfo
	if srv != nil {
		lanInfo, _ = srv.GetLANShare(res.ID)
	}

	ui.Column().Key("strictoffice-surface-"+slot+"-"+res.ID).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Background(lk.Canvas),
	).Children(func() {
		ui.Row().Key("strictoffice-toolbar-"+res.ID).Style(
			style.Width(style.Fill), style.Padding(6, 10), style.Gap(6),
			style.Align(style.Center), style.Wrap(true), style.NoShrink(true),
			style.Background(theme.SurfaceLowest),
			style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
		).Children(func() {
			s.consolePill(strictoffice.KindTitle(res.Kind), lk.Identity.Container, lk.Identity.OnContainer)

			if len(all) <= 1 {
				ui.Text(res.Name).Style(
					style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink),
					style.SingleLine(true), style.MinWidth(0),
				)
			} else {
				for _, item := range all {
					item := item
					active := item.ID == res.ID
					bg, fg := theme.SurfaceContainer, theme.Ink2
					if active {
						bg, fg = theme.RunBg, theme.RunFg
					}
					short := shortenStudioPillTitle(item.Name, 14)
					ui.Box().Key("so-sw-"+item.ID).Role(ui.RoleButton).Label(item.Name).Style(
						style.Padding(3, 7), style.Radius(999), style.Background(bg),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Children(func() {
						ui.Text(short).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						s.OnStrictOfficeOpened(s.activeSessID(), item)
					})
				}
			}

			ui.Spacer()

			if slot == "wb.preview" && s.hasTraditionalWorkbenchDoc(s.activeSessID()) {
				backText := s.tr("返回文件预览", "Back to File")
				ui.Box().Key("so-back-file-"+res.ID).Role(ui.RoleButton).Label(backText).Style(
					style.Padding(3, 8), style.Radius(8), style.Background(theme.SurfaceContainer),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(backText).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2))
				}).OnClick(func() {
					s.SetStrictOfficePreference(s.activeSessID(), false)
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
				ui.Box().Key("so-lan-btn-"+res.ID).Role(ui.RoleButton).Label(lanText).Style(
					style.Padding(3, 8), style.Radius(8), style.Background(lanBg),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(lanText).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(lanFg))
				}).OnClick(func() {
					if !lanInfo.Enabled {
						info, err := srv.SetLANShare(res.ID, true)
						if err != nil {
							s.toast(err.Error())
							return
						}
						_ = s.UI().CopyText(info.URL)
						s.toast(s.tr("已开启内网协同并复制链接：", "LAN collaboration enabled & copied: ") + info.URL)
					} else {
						_ = s.UI().CopyText(lanInfo.URL)
						s.toast(s.tr("已复制内网协同链接：", "Copied LAN URL: ") + lanInfo.URL)
					}
					s.invalidateRight()
					s.invalidate()
				})

				if lanInfo.Enabled {
					ui.Box().Key("so-lan-off-"+res.ID).Role(ui.RoleButton).Label(s.tr("停用", "Stop")).Style(
						style.Padding(3, 7), style.Radius(8), style.Background(theme.SurfaceContainer),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Children(func() {
						ui.Text(s.tr("停用", "Stop")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					}).OnClick(func() {
						_, _ = srv.SetLANShare(res.ID, false)
						s.toast(s.tr("已关闭内网协同链接", "Stopped LAN sharing"))
						s.invalidateRight()
						s.invalidate()
					})
				}
			}

			openText := s.tr("↗ 大窗", "↗ Open")
			ui.Box().Key("so-ext-open-"+res.ID).Role(ui.RoleButton).Label(openText).Style(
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

		if wv, err := s.strictOfficeWebViewFor(win, slot, res); err == nil && wv != nil {
			ui.WebView(wv).Key("so-wv-"+slot+"-"+res.ID).Style(
				style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
			)
			return
		}

		ui.Column().Key("so-headless-"+res.ID).Style(
			style.Width(style.Fill), style.Grow(1), style.Padding(18), style.Gap(8),
		).Children(func() {
			ui.Text(res.Name + " (" + strictoffice.KindTitle(res.Kind) + ")").Style(
				style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink),
			)
			ui.Text(res.Path).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink2))
			ui.Text(res.ViewURL).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3))
			if lanInfo.Enabled {
				ui.Text("LAN: " + lanInfo.URL).Style(
					style.Font(mono), style.FontSize(11.5), style.TextColor(theme.OkFg),
				)
			}
		})
	})
}

func (s *Shell) renderStrictOfficeBoardPage() {
	srv := s.StrictOfficeServer()
	if srv == nil {
		s.consolePage("c-mod-strict-office-off", "严谨 Office 协作套件",
			s.tr("模块当前未启用。", "Module is currently disabled."), nil, func() {})
		return
	}
	files := srv.ListFiles()
	st := s.strictOfficeState()
	st.mu.Lock()
	selID := st.boardFileID
	st.mu.Unlock()
	if selID == "" && len(files) > 0 {
		selID = files[0].ID
	}

	ui.Column().Key("so-board-page").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
	).Children(func() {
		ui.Row().Key("so-board-header").Style(
			style.Width(style.Fill), style.Padding(10, 14), style.Gap(8),
			style.Align(style.Center), style.Wrap(true), style.NoShrink(true),
			style.Background(theme.SurfaceLowest),
			style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Text(s.tr("严谨 Office 协作套件", "Strict Office Suite")).Style(
				style.FontSize(14), style.FontWeight(700), style.TextColor(theme.Ink),
			)
			ui.Spacer()
			for _, item := range []struct {
				kind  strictoffice.Kind
				label string
			}{
				{strictoffice.KindDocs, "+ Word (.docx)"},
				{strictoffice.KindSheets, "+ Excel (.xlsx)"},
				{strictoffice.KindSlides, "+ PPT (.pptx)"},
				{strictoffice.KindPDF, "+ PDF"},
			} {
				item := item
				s.consoleQuietBtn("so-new-"+string(item.kind), item.label, func() {
					base := s.defaultPTYWorkDir()
					if base == "" && s.mem != nil {
						base = filepath.Join(s.mem.Root(), "workspace")
					}
					res, err := srv.OpenFile(strictoffice.OpenFileRequest{
						Kind:      item.kind,
						Title:     "新建_" + string(item.kind),
						WorkDir:   base,
						SessionID: s.activeSessID(),
						Create:    true,
					})
					if err != nil {
						s.toast(err.Error())
						return
					}
					st.mu.Lock()
					st.boardFileID = res.ID
					st.mu.Unlock()
					s.invalidate()
				})
			}
		})

		if selID != "" {
			if activeRes, ok := srv.GetFile(selID); ok {
				s.renderStrictOfficeSurface(s.console.win, "board.office", activeRes, files)
				return
			}
		}

		ui.Column().Style(style.Padding(32), style.Gap(10)).Children(func() {
			ui.Text(s.tr("尚无已挂载的 Office 文档", "No strict-office documents open yet")).Style(
				style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink),
			)
			ui.Text(s.tr("点击上方按钮新建 .docx / .xlsx / .pptx / .pdf，或在对话中让 Agent 调用 strict_office 工具打开本地合同与表格原件。",
				"Create a new .docx/.xlsx/.pptx/.pdf above, or ask the Agent to open an existing document via strict_office.")).Style(
				style.FontSize(12.5), style.TextColor(theme.Ink2),
			)
		})
	})
}

func (s *Shell) handleStrictOfficeModuleAction(action string, payload map[string]any) (ModuleActionResult, error) {
	if !s.isStrictOfficeEnabled() {
		return ModuleActionResult{}, errors.New(mcpserver.StrictOfficeDisabledFallbackMessage)
	}
	srv := s.StrictOfficeServer()
	if srv == nil {
		return ModuleActionResult{}, errors.New("strict-office server failed to initialize")
	}
	strArg := func(k string) string {
		v, _ := payload[k].(string)
		return strings.TrimSpace(v)
	}
	ref := strArg("file_id")
	if ref == "" {
		ref = strArg("path")
	}

	switch strings.ToLower(strings.TrimSpace(action)) {
	case "list", "status":
		files := srv.ListFiles()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("当前共有 %d 份严谨 Office 文档", len(files)),
			Data: map[string]any{
				"files":        files,
				"availability": srv.Availability(),
			},
		}, nil

	case "open", "create":
		wd := strArg("work_dir")
		if wd == "" {
			wd = s.defaultPTYWorkDir()
		}
		res, err := srv.OpenFile(strictoffice.OpenFileRequest{
			Path:      strArg("path"),
			FileID:    strArg("file_id"),
			Kind:      strictoffice.Kind(strings.ToLower(strArg("kind"))),
			Title:     strArg("title"),
			WorkDir:   wd,
			SessionID: s.activeSessID(),
			Author:    "Agent Lite",
			Create:    strings.EqualFold(action, "create"),
		})
		if err != nil {
			return ModuleActionResult{}, err
		}
		s.OnStrictOfficeOpened(s.activeSessID(), res)
		return ModuleActionResult{
			OK:      true,
			Message: res.ViewURL,
			Data:    map[string]any{"file": res},
		}, nil

	case "delta_check", "check":
		rec, ok := srv.Store().ResolveFileRef(ref)
		if !ok {
			return ModuleActionResult{}, fmt.Errorf("file %q not found", ref)
		}
		res, err := strictoffice.CheckFileChanges(srv.Store(), rec.ID, -1, -1, s.activeSessID())
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{OK: true, Data: map[string]any{"check": res}}, nil

	case "delta":
		rec, ok := srv.Store().ResolveFileRef(ref)
		if !ok {
			return ModuleActionResult{}, fmt.Errorf("file %q not found", ref)
		}
		markRead, _ := payload["mark_read"].(bool)
		res, err := strictoffice.BuildFileDelta(srv.Store(), rec.ID, -1, -1, s.activeSessID(), strArg("scope"), markRead)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{OK: true, Data: map[string]any{"delta": res}}, nil

	case "inspect":
		rec, ok := srv.Store().ResolveFileRef(ref)
		if !ok {
			return ModuleActionResult{}, fmt.Errorf("file %q not found", ref)
		}
		incDocx, _ := payload["docx_comments"].(bool)
		incCmt, _ := payload["comments"].(bool)
		res, err := strictoffice.InspectFile(srv.Store(), rec.ID, strArg("query"), 0, 0, incDocx, incCmt)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{OK: true, Data: map[string]any{"inspect": res}}, nil

	case "annotate_docx":
		rawList, _ := json.Marshal(payload["annotations"])
		var anns []strictoffice.DocxAnnotationInput
		if err := json.Unmarshal(rawList, &anns); err != nil || len(anns) == 0 {
			return ModuleActionResult{}, errors.New("valid annotations array is required")
		}
		updated, ids, err := srv.AgentAnnotateDocx(ref, anns)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("已写入 %d 条 Word 原生审阅批注气泡", len(ids)),
			Data:    map[string]any{"file": updated, "added_comment_ids": ids},
		}, nil

	case "comments_read":
		rec, ok := srv.Store().ResolveFileRef(ref)
		if !ok {
			return ModuleActionResult{}, fmt.Errorf("file %q not found", ref)
		}
		return ModuleActionResult{
			OK:   true,
			Data: map[string]any{"comments": srv.Store().ListComments(rec.ID)},
		}, nil

	case "comments_reply":
		resolve, _ := payload["resolve"].(bool)
		thread, err := srv.AgentReplyComment(ref, strArg("comment_id"), strArg("body"), strArg("reply_to_id"), resolve)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{
			OK:      true,
			Message: "已在评论串闭环回复",
			Data:    map[string]any{"thread": thread},
		}, nil

	case "share_lan":
		enabled := true
		if b, ok := payload["enabled"].(bool); ok {
			enabled = b
		}
		info, err := srv.SetLANShare(ref, enabled)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{
			OK:      true,
			Message: info.URL,
			Data:    map[string]any{"lan": info},
		}, nil

	default:
		return ModuleActionResult{}, fmt.Errorf("unknown strict-office action %q", action)
	}
}
