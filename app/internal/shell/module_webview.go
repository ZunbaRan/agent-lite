package shell

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/modules/gateway"
	"agentlite/internal/theme"
)

type moduleRenderCtx struct {
	Window     *mygo.Window
	Host       SurfaceHost
	InstanceID string
	ProjectID  string
	Slot       string
}

// A merged fragment keeps its instance but no longer owns a native window.
func (s *Shell) moduleSurfaceContext(host SurfaceHost, f *fragment) moduleRenderCtx {
	rc := moduleRenderCtx{Host: host, Slot: "board.page", Window: s.console.win, InstanceID: "console"}
	if host == HostFloatingCard {
		rc.Window, rc.Slot = nil, "surface.page"
	}
	if f != nil {
		rc.InstanceID = f.inst
		if f.inBoard != "" {
			rc.Window, rc.Host = s.board.win, HostBoard
		} else if host == HostFloatingCard {
			rc.Window = f.win
		}
	}
	return rc
}

type moduleViewKey struct {
	win        *mygo.Window
	moduleID   string
	generation uint64
	pageID     string
	projectID  string
	slot       string
	instanceID string
}

type moduleWebViewEntry struct {
	wv         *mygo.WebView
	token      string
	moduleID   string
	generation uint64
	instanceID string
	projectID  string
	lastUsed   time.Time

	root      string
	host      SurfaceHost
	themeJSON string
	evalMu    sync.Mutex
}

type moduleWebViewHost struct {
	mu      sync.Mutex
	views   map[moduleViewKey]*moduleWebViewEntry
	onClose map[*mygo.Window]func()
}

func (s *Shell) moduleWebViews() *moduleWebViewHost {
	s.modRTMu.Lock()
	defer s.modRTMu.Unlock()
	if s.modWV == nil {
		s.modWV = &moduleWebViewHost{
			views:   make(map[moduleViewKey]*moduleWebViewEntry),
			onClose: make(map[*mygo.Window]func()),
		}
	}
	return s.modWV
}

func moduleWebViewKey(rc moduleRenderCtx, mod AgentLiteModule, pageID string) moduleViewKey {
	return moduleViewKey{
		win: rc.Window, moduleID: mod.ID, generation: max(mod.Generation, 1),
		pageID: pageID, projectID: rc.ProjectID, slot: rc.Slot, instanceID: rc.InstanceID,
	}
}

// The Gateway shares an origin across modules. Only documents inside this
// module's generation may receive its session, including after navigation.
func moduleDocumentAllowed(root, raw string) bool {
	if root == "" || !strings.HasPrefix(raw, root) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || strings.ContainsAny(u.Path, "\\\x00") {
		return false
	}
	return fs.ValidPath(strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "/"))
}

func moduleBootstrapScript(current string, grant gateway.SessionGrant, key moduleViewKey, host SurfaceHost, snapshot string) (string, error) {
	meta, err := json.Marshal(map[string]any{
		"context": map[string]any{
			"module_id": grant.ModuleID, "generation": grant.Generation,
			"instance_id": grant.InstanceID, "project_id": grant.ProjectID,
			"permissions": grant.Permissions, "page_id": key.pageID,
			"host": host, "slot": key.slot,
		},
		"theme": json.RawMessage(snapshot),
	})
	if err != nil {
		return "", err
	}
	location, _ := json.Marshal(current)
	secret, _ := json.Marshal(grant.Token)
	// Check again in the evaluated document in case it navigated after URL().
	return fmt.Sprintf(`window.location.href === %s && typeof window.__AGENTLITE_BOOTSTRAP__ === "function" && window.__AGENTLITE_BOOTSTRAP__(%s, %s)`, location, secret, meta), nil
}

// Both operations run off the render thread. Serialize deliveries to each
// page and read the latest snapshot so a delayed bootstrap cannot revert it.
func (h *moduleWebViewHost) deliver(key moduleViewKey, e *moduleWebViewEntry, tokens *gateway.TokenManager, bootstrap bool) {
	e.evalMu.Lock()
	defer e.evalMu.Unlock()
	h.mu.Lock()
	active, snapshot := h.views[key] == e, e.themeJSON
	h.mu.Unlock()
	if !active || e.wv.IsDestroyed() {
		return
	}
	page := e.wv.Page()
	current := page.URL()
	if !moduleDocumentAllowed(e.root, current) {
		return
	}
	if bootstrap {
		grant, ok := tokens.Lookup(e.token)
		if !ok {
			return
		}
		if script, err := moduleBootstrapScript(current, grant, key, e.host, snapshot); err == nil {
			_, _ = page.Eval(script)
		}
		return
	}
	location, _ := json.Marshal(current)
	_, _ = page.Eval(fmt.Sprintf(`window.location.href === %s && typeof window.__AGENTLITE_EMIT__ === "function" && window.__AGENTLITE_EMIT__("theme.changed", %s)`, location, snapshot))
}

// Snapshots are taken on the UI thread. A board and a floating card can have
// different canvas colors even when displaying the same module.
func (s *Shell) moduleViewTheme(modID string, host SurfaceHost) (string, string) {
	snapshot := s.moduleRuntime().ThemeSnapshot(modID)
	lookHost := theme.HostBoard
	if host == HostFloatingCard {
		lookHost = theme.HostCard
	}
	canvas := theme.Resolve(theme.LookCtx{Host: lookHost}).Canvas
	bg := colorToHex(canvas, theme.Skin() == theme.SkinDark)
	snapshot["canvas"] = bg
	raw, _ := json.Marshal(snapshot)
	return string(raw), bg
}

func (s *Shell) syncModuleWebViewThemes() {
	h := s.moduleWebViews()
	h.mu.Lock()
	type update struct {
		key   moduleViewKey
		entry *moduleWebViewEntry
		bg    string
	}
	var changes []update
	for key, e := range h.views {
		snapshot, bg := s.moduleViewTheme(key.moduleID, e.host)
		if snapshot == e.themeJSON {
			continue
		}
		e.themeJSON = snapshot
		if e.wv != nil && !e.wv.IsDestroyed() {
			changes = append(changes, update{key, e, bg})
		}
	}
	h.mu.Unlock()
	for _, change := range changes {
		_ = change.entry.wv.SetBackgroundColor(change.bg)
		go h.deliver(change.key, change.entry, s.moduleRuntime().tokens, false)
	}
}

// Called from MyGo's UI thread. Reserve the key before entering native code
// so a simultaneous disable or window close can invalidate the creation.
func (s *Shell) moduleWebView(rc moduleRenderCtx, mod AgentLiteModule, pageID, entry string, scrollToContainer bool) (*moduleWebViewEntry, error) {
	key := moduleWebViewKey(rc, mod, pageID)
	h := s.moduleWebViews()
	h.mu.Lock()
	if e := h.views[key]; e != nil {
		e.lastUsed = time.Now()
		h.mu.Unlock()
		return e, nil
	}
	h.mu.Unlock()

	gw, err := s.ensureModuleGateway()
	if err != nil {
		return nil, err
	}
	root := gw.BaseURL() + "/m/" + mod.ID + "/" + fmt.Sprint(key.generation) + "/"
	rel := strings.TrimPrefix(strings.TrimSpace(entry), "/")
	if !fs.ValidPath(rel) || rel == "." || strings.ContainsAny(rel, "\\\x00") {
		return nil, fmt.Errorf("invalid module entry")
	}
	entryURL := root + (&url.URL{Path: rel}).EscapedPath()
	snapshot, bg := s.moduleViewTheme(mod.ID, rc.Host)
	h.mu.Lock()
	current, enabled := s.moduleRegistry().Lookup(mod.ID)
	if !enabled || current.Generation != mod.Generation {
		h.mu.Unlock()
		return nil, fmt.Errorf("module no longer available")
	}
	token, err := s.issueModuleSessionToken(mod, "webview", rc.InstanceID, rc.ProjectID)
	if err != nil {
		h.mu.Unlock()
		return nil, err
	}
	e := &moduleWebViewEntry{
		token: token, moduleID: mod.ID, generation: key.generation, instanceID: rc.InstanceID,
		projectID: rc.ProjectID, lastUsed: time.Now(), root: root, host: rc.Host, themeJSON: snapshot,
	}
	h.views[key] = e
	h.mu.Unlock()

	wv, err := rc.Window.NewWebView(mygo.WebViewOptions{
		URL: entryURL, Page: mygo.PageOptions{Untrusted: true, Session: mygo.NewEphemeralSession()},
		BackgroundColor: bg, ScrollToContainer: scrollToContainer,
	})
	h.mu.Lock()
	if err != nil || h.views[key] != e {
		if h.views[key] == e {
			delete(h.views, key)
		}
		h.mu.Unlock()
		gw.Tokens().RevokeToken(token)
		if wv != nil {
			wv.Destroy()
		}
		if err == nil {
			err = fmt.Errorf("module view closed")
		}
		return nil, err
	}
	e.wv = wv
	if h.onClose[rc.Window] == nil {
		h.onClose[rc.Window] = rc.Window.OnClosed(func() { s.destroyWindowModuleWebViews(rc.Window) })
	}
	page := wv.Page()
	page.OnWillNavigate(func(ev *mygo.NavigateEvent) {
		if !moduleDocumentAllowed(root, ev.URL) {
			ev.PreventDefault()
		}
	})
	page.OnDOMReady(func() { go h.deliver(key, e, gw.Tokens(), true) })
	h.mu.Unlock()
	return e, nil
}

func (s *Shell) removeModuleWebViews(match func(moduleViewKey) bool) {
	h := s.moduleWebViews()
	h.mu.Lock()
	var removed []*moduleWebViewEntry
	live := make(map[*mygo.Window]bool)
	for key, e := range h.views {
		if match(key) {
			delete(h.views, key)
			removed = append(removed, e)
		} else {
			live[key.win] = true
		}
	}
	for win, off := range h.onClose {
		if !live[win] {
			off()
			delete(h.onClose, win)
		}
	}
	h.mu.Unlock()
	// Revoke before destroying. Both cancellation and native teardown may
	// call back into the host, so neither runs with the cache locked.
	for _, e := range removed {
		s.moduleRuntime().tokens.RevokeToken(e.token)
	}
	for _, e := range removed {
		if e.wv != nil && !e.wv.IsDestroyed() {
			e.wv.Destroy()
		}
	}
}

func (s *Shell) destroyModuleWebViews(modID string) {
	s.removeModuleWebViews(func(k moduleViewKey) bool { return k.moduleID == modID })
}

func (s *Shell) destroyWindowModuleWebViews(win *mygo.Window) {
	s.removeModuleWebViews(func(k moduleViewKey) bool { return k.win == win })
}

func (s *Shell) closeAllModuleWebViews() {
	s.removeModuleWebViews(func(moduleViewKey) bool { return true })
}

func (s *Shell) renderConsoleModuleWebPage(mod AgentLiteModule, page ModulePageSpec) {
	lk := curLook()
	ui.Column().Key("c-mod-page-"+mod.ID+"-"+page.ID).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Padding(14, 16, 16, 16), style.Gap(12), style.Background(lk.Canvas),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true), style.NoShrink(true)).Children(func() {
			ui.Text(page.Title).Style(style.Font(theme.Display), style.FontSize(lk.Type.Title),
				style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true), style.MinWidth(0))
			label := mod.Name
			if mod.Version != "" {
				label += " · v" + mod.Version
			}
			s.consolePill(label, lk.Identity.Container, lk.Identity.OnContainer)
			ui.Spacer()
			s.consoleTintedBtn("mod-pg-pop", s.tr("弹出悬浮窗", "Pop out"), func() {
				if _, err := s.TearOutSurface("module:" + mod.ID + "/" + page.ID); err != nil {
					s.toast(s.tr("无法打开悬浮窗", "Could not open floating window"))
				}
			})
			s.consoleQuietBtn("mod-pg-back", s.tr("← 返回扩展", "← Extensions"), func() {
				s.consoleSwitchView(cViewExtensions)
			})
		})
		s.renderExternalModulePage(moduleRenderCtx{
			Window: s.console.win, Host: HostBoard, InstanceID: "console:" + mod.ID + ":" + page.ID, Slot: "board.page",
		}, mod, page)
	})
}

func (s *Shell) renderExternalModulePage(rc moduleRenderCtx, mod AgentLiteModule, page ModulePageSpec) {
	s.renderModuleWebView(rc, mod, page.ID, page.Title, page.Entry, false, 0)
}

func (s *Shell) renderExternalProjectPanel(rc moduleRenderCtx, mod AgentLiteModule, panel ProjectPanelViewSpec, projectID string) {
	height := panel.Height
	if height <= 0 {
		height = 360
	}
	rc.ProjectID = projectID
	rc.InstanceID += ":project:" + projectID + ":" + mod.ID + ":" + panel.ID
	rc.Slot = strings.TrimSpace(panel.Slot)
	if rc.Slot == "" {
		rc.Slot = "project.businessPanel"
	}
	s.renderModuleWebView(rc, mod, panel.ID, s.tr("项目面板", "Project panel"), panel.Entry, panel.ScrollToContainer, clamp(height, 180, 720))
}

func (s *Shell) renderModuleWebView(rc moduleRenderCtx, mod AgentLiteModule, id, title, path string, scrollToContainer bool, height int) {
	key := "module-webview:" + rc.InstanceID + ":" + rc.Slot + ":" + id
	size := style.Of(style.Grow(1), style.MinHeight(0))
	if height > 0 {
		size = style.Of(style.Height(float32(height)), style.NoShrink(true))
	}
	status := s.tr("当前环境不支持 WebView", "WebView unavailable in this environment")
	if rc.Window != nil && mygo.WebViewAvailable() {
		entry, err := s.moduleWebView(rc, mod, id, path, scrollToContainer)
		if err == nil {
			ui.Watch(s.themeSig().Get, func(_, _ *ui.Theme) { s.syncModuleWebViewThemes() })
			ui.WebView(entry.wv).Key(key).Style(style.Width(style.Fill), size, style.Radius(12))
			return
		}
		status = s.tr("WebView 启动失败", "WebView failed to start")
	}

	lk := curLook()
	ui.Column().Key(key+"-fallback").Style(style.Width(style.Fill), size, style.Gap(8),
		style.Padding(16), style.Radius(12), style.Background(lk.Tile), style.BorderWidth(lk.TileBorderW),
		style.BorderColor(lk.TileBorder)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Wrap(true), style.Gap(8)).Children(func() {
			ui.Text(title).Style(style.FontSize(lk.Type.Title), style.FontWeight(600), style.TextColor(theme.Ink))
			s.consolePill(mod.Name, lk.Identity.Container, lk.Identity.OnContainer)
		})
		ui.Text(path).Style(style.Font(mono), style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink2))
		if rc.ProjectID != "" {
			ui.Text(rc.ProjectID).Style(style.Font(mono), style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink2))
		}
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			for _, permission := range s.ModuleGrantFor(mod.ID).GrantedPermissions {
				s.consolePill(permission, theme.SurfaceContainer, theme.Ink2)
			}
		})
		ui.Text(status).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3))
	})
}
