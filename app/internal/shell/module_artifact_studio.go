package shell

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/artifact/formats"
	"agentlite/internal/mcpserver"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/theme"
)

const (
	artifactStudioModuleID        = oabridge.BuiltinModuleID
	artifactStudioPageID          = "studio"
	studioDisabledFallbackMessage = mcpserver.StudioDisabledFallbackMessage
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
	mu                 sync.Mutex
	srv                *oabridge.Server
	lastSkin           string
	selectedRoot       map[string]string // sessionID -> selected artifact root
	rootSessions       map[string]string // cleanRoot -> originating sessionID
	provLoaded         bool
	preferStudio       map[string]bool // sessionID -> prefer studio over traditional file preview
	webviews           map[studioWebViewKey]*mygo.WebView
	webviewCompact     map[studioWebViewKey]bool // the shell each WebView was last told to use
	pendingFocusCell   map[string]string         // canonicalRoot -> "Sheet!Cell" target focus
	onWinClose         map[*mygo.Window]func()
	boardRoot          string // selected artifact root on the dedicated Board page
	boardDetailOpen    bool
	boardGalleryForced bool
	galleryQuery       string
	galleryTypeFilter  string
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
			selectedRoot:   map[string]string{},
			rootSessions:   map[string]string{},
			preferStudio:   map[string]bool{},
			webviews:         map[studioWebViewKey]*mygo.WebView{},
			webviewCompact:   map[studioWebViewKey]bool{},
			pendingFocusCell: map[string]string{},
			onWinClose:       map[*mygo.Window]func(){},
		}
		studioStates[s] = st
	}
	return st
}

func (s *Shell) isArtifactStudioEnabled() bool {
	if s == nil {
		return false
	}
	mod, ok := s.moduleRegistry().Lookup(artifactStudioModuleID)
	return ok && mod.Enabled
}

// IsArtifactStudioEnabled implements mcpserver.ArtifactStudioEnableChecker.
func (s *Shell) IsArtifactStudioEnabled() bool {
	return s.isArtifactStudioEnabled()
}

func studioTypeShortBadge(typ string) string {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case oabridge.TypeDocs:
		return "文档"
	case oabridge.TypeDesign:
		return "设计"
	case oabridge.TypeDesignSystem:
		return "规范"
	case oabridge.TypeSlides:
		return "演示"
	case oabridge.TypeSheets:
		return "表格"
	case oabridge.TypeWhiteboard:
		return "白板"
	case oabridge.TypeCanvas:
		return "画布"
	case oabridge.TypeVerify:
		return "验收"
	default:
		return "工坊"
	}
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
	srv.SetSuggestionDecisionHook(s.handleStudioSuggestionDecided)
	mcpserver.RegisterStudioServerEnabledFunc(srv, s.isArtifactStudioEnabled)
	st.srv = srv
	st.lastSkin = skin
	return st.srv
}

func (s *Shell) destroyAllStudioWebViews() {
	if s == nil {
		return
	}
	studioStateMu.Lock()
	st := studioStates[s]
	studioStateMu.Unlock()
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
		delete(st.webviewCompact, k)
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
		delete(st.webviewCompact, k)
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
		mcpserver.RegisterStudioServerEnabledFunc(srv, nil)
		_ = srv.Close()
	}
}

func (s *Shell) studioProvenancePath() string {
	base := strings.TrimSpace(s.modulesDataRoot())
	if base == "" {
		return ""
	}
	return filepath.Join(base, artifactStudioModuleID, "provenance.json")
}

func (s *Shell) ensureStudioProvenanceLoaded(st *studioShellState) {
	if st == nil {
		return
	}
	st.mu.Lock()
	if st.provLoaded {
		st.mu.Unlock()
		return
	}
	st.provLoaded = true
	p := s.studioProvenancePath()
	st.mu.Unlock()
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var m map[string]string
	if json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return
	}
	st.mu.Lock()
	for k, v := range m {
		if st.rootSessions[k] == "" && v != "" {
			st.rootSessions[k] = v
		}
	}
	st.mu.Unlock()
}

func (s *Shell) recordStudioRootSession(root, sessionID string) {
	cleanRoot := filepath.Clean(strings.TrimSpace(root))
	sid := strings.TrimSpace(sessionID)
	if s == nil || cleanRoot == "" || cleanRoot == "." || sid == "" {
		return
	}
	st := s.studioState()
	s.ensureStudioProvenanceLoaded(st)
	st.mu.Lock()
	if st.rootSessions[cleanRoot] == sid {
		st.mu.Unlock()
		return
	}
	st.rootSessions[cleanRoot] = sid
	snap := make(map[string]string, len(st.rootSessions))
	for k, v := range st.rootSessions {
		snap[k] = v
	}
	st.mu.Unlock()

	if p := s.studioProvenancePath(); p != "" {
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		if raw, err := json.MarshalIndent(snap, "", "  "); err == nil {
			_ = os.WriteFile(p, append(raw, '\n'), 0o600)
		}
	}
}

type studioGalleryItem struct {
	Root      string
	Type      string
	Title     string
	SessionID string
	UpdatedAt time.Time
}

func (s *Shell) resolveStudioOriginSession(cleanRoot, explicitSID string) string {
	if strings.TrimSpace(explicitSID) != "" {
		return strings.TrimSpace(explicitSID)
	}
	st := s.studioState()
	s.ensureStudioProvenanceLoaded(st)
	st.mu.Lock()
	if sid := st.rootSessions[cleanRoot]; sid != "" {
		st.mu.Unlock()
		return sid
	}
	for sid, sel := range st.selectedRoot {
		if filepath.Clean(sel) == cleanRoot && sid != "" {
			st.mu.Unlock()
			return sid
		}
	}
	st.mu.Unlock()

	for i := range s.sess.records {
		rec := &s.sess.records[i]
		for _, wd := range []string{s.explicitBoundWorkDir(rec), strings.TrimSpace(rec.WorkDir)} {
			if wd == "" {
				continue
			}
			cwd := filepath.Clean(wd)
			if cleanRoot == cwd || strings.HasPrefix(cleanRoot, cwd+string(filepath.Separator)) {
				return rec.ID
			}
		}
		if s.mem != nil {
			if sd, err := s.mem.SessionDir(rec.ID); err == nil && sd != "" {
				csd := filepath.Clean(sd)
				if cleanRoot == csd || strings.HasPrefix(cleanRoot, csd+string(filepath.Separator)) {
					return rec.ID
				}
			}
		}
	}
	return ""
}

func (s *Shell) allStudioGalleryItems(srv *oabridge.Server) []studioGalleryItem {
	seen := map[string]int{}
	var items []studioGalleryItem
	add := func(root, typ, title, sid string) {
		clean := filepath.Clean(strings.TrimSpace(root))
		if clean == "" || clean == "." {
			return
		}
		if typ == "" {
			typ = oabridge.DetectType(clean)
		}
		if typ == "" {
			return
		}
		if title == "" {
			title = oabridge.ReadIndexTitle(clean, typ)
		}
		resolvedSID := s.resolveStudioOriginSession(clean, sid)
		var modTime time.Time
		if fi, err := os.Stat(clean); err == nil {
			modTime = fi.ModTime()
		}
		if idx, ok := seen[clean]; ok {
			if items[idx].SessionID == "" && resolvedSID != "" {
				items[idx].SessionID = resolvedSID
			}
			if title != "" {
				items[idx].Title = title
			}
			return
		}
		seen[clean] = len(items)
		items = append(items, studioGalleryItem{
			Root:      clean,
			Type:      typ,
			Title:     title,
			SessionID: resolvedSID,
			UpdatedAt: modTime,
		})
	}

	if srv != nil {
		for _, o := range srv.ListOpen() {
			add(o.Root, o.Type, o.Title, o.SessionID)
		}
	}
	for _, w := range s.workspaceStudioArtifacts() {
		add(w.Root, w.Type, w.Title, s.activeSessID())
	}
	for i := range s.sess.records {
		rec := &s.sess.records[i]
		for _, wd := range []string{s.explicitBoundWorkDir(rec), strings.TrimSpace(rec.WorkDir)} {
			if wd == "" {
				continue
			}
			for _, w := range oabridge.ScanWorkspaceArtifacts(wd) {
				add(w.Root, w.Type, w.Title, rec.ID)
			}
		}
		if s.mem != nil {
			if sd, err := s.mem.SessionDir(rec.ID); err == nil && sd != "" {
				for _, w := range oabridge.ScanWorkspaceArtifacts(sd) {
					add(w.Root, w.Type, w.Title, rec.ID)
				}
			}
		}
	}
	if defWD := s.defaultPTYWorkDir(); defWD != "" {
		for _, w := range oabridge.ScanWorkspaceArtifacts(defWD) {
			add(w.Root, w.Type, w.Title, "")
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].UpdatedAt.Equal(items[j].UpdatedAt) {
			return items[i].UpdatedAt.After(items[j].UpdatedAt)
		}
		return items[i].Root < items[j].Root
	})
	return items
}

// OnStudioArtifactOpened is called when `artifact_studio` creates or opens an artifact
// inside a session so Workboard's right split pane focuses it immediately.
func (s *Shell) OnStudioArtifactOpened(sessionID string, res oabridge.OpenResult) {
	if !s.isArtifactStudioEnabled() || strings.TrimSpace(res.Root) == "" {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid != "" {
		s.recordStudioRootSession(res.Root, sid)
	}
	st := s.studioState()
	st.mu.Lock()
	if sid != "" {
		st.selectedRoot[sid] = res.Root
		st.preferStudio[sid] = true
	}
	st.boardRoot = res.Root
	st.mu.Unlock()
	if sid != "" {
		s.SetStrictOfficePreference(sid, false)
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

// SetStudioPreference controls whether Workbench's right split pane prefers
// displaying an interactive Studio project over the open native single-file viewer.
func (s *Shell) SetStudioPreference(sessionID string, prefer bool) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	st := s.studioState()
	st.mu.Lock()
	st.preferStudio[strings.TrimSpace(sessionID)] = prefer
	st.mu.Unlock()
}

func (s *Shell) clearStudioPreferForSession(sessionID string) {
	s.SetStudioPreference(sessionID, false)
}

func (s *Shell) wbSelectStudioArtifact(root string) {
	if !s.isArtifactStudioEnabled() || strings.TrimSpace(root) == "" {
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
	if sid != "" {
		s.SetStrictOfficePreference(sid, false)
		s.SetBuilderPreference(sid, false)
	}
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
	if !s.isArtifactStudioEnabled() {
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

func (s *Shell) hasTraditionalWorkbenchDoc(sessionID string) bool {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return false
	}
	return s.artifactUI != nil && s.artifactUI.board != nil && s.artifactUI.board.doc != nil && s.artifactUI.board.doc.session == sessionID
}

func (s *Shell) activeStudioArtifactForWorkbench() (oabridge.OpenResult, []oabridge.DetectedArtifact, bool) {
	if !s.isArtifactStudioEnabled() {
		s.destroyAllStudioWebViews()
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

	if s.hasTraditionalWorkbenchDoc(sid) && !prefer {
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

// studioHostURL adds the host's view options to an editor URL and keeps its
// own parameters (lang, al_skin). artboard shows one Design board alone.
func studioHostURL(viewURL string, compact bool, artboard string) string {
	return studioHostURLWithCell(viewURL, compact, artboard, "")
}

func studioHostURLWithCell(viewURL string, compact bool, artboard, focusCell string) string {
	u, err := url.Parse(viewURL)
	if err != nil {
		return viewURL
	}
	q := u.Query()
	if compact {
		q.Set("al_compact", "1")
	}
	if artboard != "" {
		q.Set("al_artboard", artboard)
	}
	if strings.TrimSpace(focusCell) != "" {
		q.Set("al_cell", strings.TrimSpace(focusCell))
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (s *Shell) setStudioSheetsFocusCell(root, cellAddr string) {
	if s == nil {
		return
	}
	canon := canonicalTargetKey(root)
	addr := strings.TrimSpace(cellAddr)
	if canon == "" || addr == "" {
		return
	}
	st := s.studioState()
	st.mu.Lock()
	if st.pendingFocusCell == nil {
		st.pendingFocusCell = map[string]string{}
	}
	st.pendingFocusCell[canon] = addr
	var livePages []*mygo.Page
	for k, wv := range st.webviews {
		if wv != nil && !wv.IsDestroyed() && canonicalTargetKey(k.root) == canon {
			livePages = append(livePages, wv.Page())
		}
	}
	st.mu.Unlock()

	if len(livePages) > 0 {
		rawAddr, _ := json.Marshal(addr)
		js := fmt.Sprintf(`typeof window.__AGENTLITE_JUMP_CELL__ === "function" && window.__AGENTLITE_JUMP_CELL__(%s)`, string(rawAddr))
		for _, pg := range livePages {
			go func(p *mygo.Page) {
				_, _ = p.Eval(js)
			}(pg)
		}
	}
}

func (s *Shell) peekStudioFocusCell(root string) string {
	if s == nil {
		return ""
	}
	canon := canonicalTargetKey(root)
	if canon == "" {
		return ""
	}
	st := s.studioState()
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.pendingFocusCell[canon]
}

func studioCompactScript(compact bool) string {
	return fmt.Sprintf(`window.__AGENTLITE_SET_COMPACT && window.__AGENTLITE_SET_COMPACT(%t)`, compact)
}

func (s *Shell) studioWebViewFor(win *mygo.Window, slot string, res oabridge.OpenResult, compact bool, artboard string) (*mygo.WebView, error) {
	if win == nil || !mygo.WebViewAvailable() {
		return nil, fmt.Errorf("webview unavailable")
	}
	key := studioWebViewKey{win: win, slot: slot, root: res.Root}
	canonRoot := canonicalTargetKey(res.Root)
	st := s.studioState()
	st.mu.Lock()
	focusCell := st.pendingFocusCell[canonRoot]
	if existing := st.webviews[key]; existing != nil && !existing.IsDestroyed() {
		changed := st.webviewCompact[key] != compact
		st.webviewCompact[key] = compact
		if focusCell != "" {
			delete(st.pendingFocusCell, canonRoot)
		}
		st.mu.Unlock()
		if changed {
			// Morph in place: a reload would lose the editor's state.
			go func(p *mygo.Page) {
				_, _ = p.Eval(studioCompactScript(compact))
			}(existing.Page())
		}
		if focusCell != "" {
			rawAddr, _ := json.Marshal(focusCell)
			js := fmt.Sprintf(`typeof window.__AGENTLITE_JUMP_CELL__ === "function" && window.__AGENTLITE_JUMP_CELL__(%s)`, string(rawAddr))
			go func(p *mygo.Page) {
				_, _ = p.Eval(js)
			}(existing.Page())
		}
		return existing, nil
	}
	st.mu.Unlock()

	skin := theme.Skin()
	s.ArtifactStudioServer().SetHostSkin(skin)
	bg := oabridge.StudioBackgroundForSkin(skin)
	wv, err := win.NewWebView(mygo.WebViewOptions{
		URL:               studioHostURLWithCell(res.ViewURL, compact, artboard, focusCell),
		BackgroundColor:   bg,
		ScrollToContainer: false,
	})
	if err != nil {
		return nil, err
	}
	wv.Page().OnDOMReady(func() {
		curSkin := theme.Skin()
		rawSkin, _ := json.Marshal(curSkin)
		// The card may have crossed the breakpoint while the page was loading.
		st.mu.Lock()
		curCompact := st.webviewCompact[key]
		curFocus := st.pendingFocusCell[canonRoot]
		if curFocus != "" {
			delete(st.pendingFocusCell, canonRoot)
		}
		st.mu.Unlock()
		go func(p *mygo.Page, js, cell string) {
			_, _ = p.Eval(js)
			_, _ = p.Eval(studioCompactScript(curCompact))
			if cell != "" {
				rawAddr, _ := json.Marshal(cell)
				_, _ = p.Eval(fmt.Sprintf(`typeof window.__AGENTLITE_JUMP_CELL__ === "function" && window.__AGENTLITE_JUMP_CELL__(%s)`, string(rawAddr)))
			}
		}(wv.Page(), fmt.Sprintf(`typeof window.__AGENTLITE_SET_SKIN__ === "function" && window.__AGENTLITE_SET_SKIN__(%s)`, string(rawSkin)), curFocus)
	})
	st.mu.Lock()
	if prev := st.webviews[key]; prev != nil && prev != wv && !prev.IsDestroyed() {
		prev.Destroy()
	}
	st.webviews[key] = wv
	st.webviewCompact[key] = compact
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
			delete(st.webviewCompact, k)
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
	s.renderStudioSurface(s.activeSurfaceWindow(), s.activeSurfaceInstanceKey("wb.preview"), res, all)
}

// openStudioProject selects a project on the page scope belongs to, "" for the
// list. A card keeps its own selection, so it never moves the Board's page.
func (s *Shell) openStudioProject(sc spatialScope, root string) {
	if sc.f != nil {
		sc.set("studio.item", root)
		return
	}
	st := s.studioState()
	st.mu.Lock()
	if root != "" {
		st.boardRoot = root
	}
	st.boardDetailOpen = root != ""
	st.boardGalleryForced = root == ""
	st.mu.Unlock()
	s.invalidate()
}

// renderStudioLiveView mounts the live editor in win, without a toolbar (or a
// deterministic headless card in unit tests).
func (s *Shell) renderStudioLiveView(win *mygo.Window, slot string, res oabridge.OpenResult, compact bool, artboard string) {
	if wv, err := s.studioWebViewFor(win, slot, res, compact, artboard); err == nil && wv != nil {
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
		ui.Text(studioHostURLWithCell(res.ViewURL, compact, artboard, s.peekStudioFocusCell(res.Root))).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3))
		if lanInfo, _ := s.ArtifactStudioServer().GetLANShare(res.Root); lanInfo.Enabled {
			ui.Text("LAN: " + lanInfo.URL + " (" + lanInfo.Role + ")").Style(
				style.Font(mono), style.FontSize(11.5), style.TextColor(theme.OkFg),
			)
		}
	})
}

func (s *Shell) renderStudioSurface(win *mygo.Window, slot string, res oabridge.OpenResult, all []oabridge.DetectedArtifact) {
	lk := curLook()
	srv := s.ArtifactStudioServer()
	lanInfo, _ := srv.GetLANShare(res.Root)
	// A torn-out card's slot carries its instance after the base name.
	isBoard := strings.HasPrefix(slot, "board.studio")
	sc := s.captureSpatialScope()

	ui.Column().Key("studio-surface-"+slot+"-"+res.ID).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Background(lk.Canvas),
	).Children(func() {
		if sc.compact {
			var back func()
			if isBoard {
				back = func() { s.openStudioProject(sc, "") }
			}
			s.compactItemHeader("studio-compact-hd", s.tr("← 列表", "← List"), res.Title, back, nil, studioSurfaceID(res))
			s.renderStudioCandidateBanners(res, true)
			s.renderStudioLiveView(win, slot, res, true, "")
			return
		}
		// Compact Studio Header Toolbar (1–2 tidy rows without duplicate title or pill-order jumps)
		ui.Row().Key("studio-toolbar-"+res.ID).Style(
			style.Width(style.Fill), style.Padding(6, 10), style.Gap(6),
			style.Align(style.Center), style.Wrap(true), style.NoShrink(true),
			style.Background(theme.SurfaceLowest),
			style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
		).Children(func() {
			if isBoard {
				backLbl := fmt.Sprintf(s.tr("← 作品列表 (%d)", "← Studio List (%d)"), len(all))
				ui.Box().Key("studio-back-gallery-"+res.ID).Role(ui.RoleButton).Label(backLbl).Style(
					style.Padding(4, 9), style.Radius(8), style.Background(theme.SurfaceContainer),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(backLbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink))
				}).OnClick(func() { s.openStudioProject(sc, "") })
			}

			s.consolePill(oabridge.StudioTypeTitle(res.Type), lk.Identity.Container, lk.Identity.OnContainer)

			if isBoard || len(all) <= 1 {
				ui.Text(res.Title).Style(
					style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
					style.SingleLine(true), style.MinWidth(0),
				)
			} else {
				// Multi-artifact switcher pills in stable directory order (Workbench session split-pane only)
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

			if isBoard {
				originSID := s.resolveStudioOriginSession(filepath.Clean(res.Root), res.SessionID)
				sessTitle, hasSess := s.sessionProvenanceInfo(originSID)
				provLabel := s.tr("💬 新对话迭代 ↗", "💬 Iterate in Chat ↗")
				if hasSess {
					provLabel = fmt.Sprintf(s.tr("💬 来源：%s ↗", "💬 From: %s ↗"), shortenStudioPillTitle(sessTitle, 16))
				}
				ui.Box().Key("studio-prov-"+res.ID).Role(ui.RoleButton).Label(provLabel).Style(
					style.Padding(3, 8), style.Radius(999), style.Background(theme.SurfaceLow),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(provLabel).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
				}).OnClick(func() {
					hint := ""
					if !hasSess {
						hint = fmt.Sprintf("请使用 artifact_studio 继续编辑「%s」（root=%s）：", res.Title, res.Root)
					} else {
						s.OnStudioArtifactOpened(originSID, res)
					}
					s.jumpToOriginSessionOrCreate(originSID, "工坊 · "+res.Title, hint, func(newSID string) {
						s.recordStudioRootSession(res.Root, newSID)
						s.OnStudioArtifactOpened(newSID, res)
					})
				})
			}

			ui.Spacer()

			if strings.HasPrefix(slot, "wb.preview") && s.hasTraditionalWorkbenchDoc(s.activeSessID()) {
				backText := s.tr("返回文件预览", "Back to File")
				ui.Box().Key("studio-back-file-"+res.ID).Role(ui.RoleButton).Label(backText).Style(
					style.Padding(3, 8), style.Radius(8), style.Background(theme.SurfaceContainer),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
					ui.Text(backText).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2))
				}).OnClick(func() {
					s.SetStudioPreference(s.activeSessID(), false)
					s.invalidateRight()
					s.invalidate()
				})
			}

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

		s.renderStudioCandidateBanners(res, false)
		s.renderStudioLiveView(win, slot, res, false, "")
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
		Name:          "Artifacts Studio",
		Version:       oabridge.BuiltinModuleVersion,
		Author:        "Agent Lite Official",
		Seed:          "#C96442",
		Description:   "100% 自研纯 Go 零 Node 协作工坊扩展：覆盖 Docs 多页签协作云文档（修订建议与 Word 直出）、Design 无限画布（原生标准 HTML5 画板与原型）、Design System 设计系统、Slides 演示文稿（原生 .pptx 直出）、Sheets 多表公式工作簿（原生 workbook.xlsx）、Whiteboard 无限白板与 Verify 设计/实现双栏验收器，支持圈点红批与局域网多人协同共创。",
		Enabled:       true,
		SkillName:     artifactStudioModuleID,
		SkillMarkdown: skillMD,
		Actions: []ModuleActionSpec{
			{Name: "list", Description: "列出当前已打开与工作区内的所有 Artifacts Studio 产物", ReadOnly: true},
			{Name: "create", Description: "新建一套工坊产物（type: docs|design|design-system|slides|sheets|whiteboard|verify）", ParamsHint: `{"type":"docs","title":"Q4 产品规划方案"}`},
			{Name: "doc_read", Description: "读取协作云文档页签正文、目录大纲、字数统计与修订建议状态", ParamsHint: `{"root":"..."}`, ReadOnly: true},
			{Name: "doc_write", Description: "新建或更新协作云文档页签 Markdown 正文", ParamsHint: `{"root":"...","tab_id":"main","tab_title":"正文","content":"# 标题\n"}`},
			{Name: "doc_suggest", Description: "向协作云文档提交一条修订建议卡片（红绿对比，用户可接受或拒绝）", ParamsHint: `{"root":"...","tab_id":"main","anchor":"...","original":"...","replacement":"...","rationale":"..."}`},
			{Name: "doc_export", Description: "将协作云文档导出为 .docx 或 .md 文件", ParamsHint: `{"root":"...","format":"docx","tab_id":"","file":""}`},
			{Name: "slides_export", Description: "将 Slides 演示文稿导出为原生 16:9 PowerPoint (.pptx) 文件", ParamsHint: `{"root":"...","file":""}`},
			{Name: "share_lan", Description: "开启或切换局域网内网评审链接权限（role: commenter|editor|viewer）", ParamsHint: `{"root":"...","enabled":true,"role":"commenter"}`},
		},
		Pages: []ModulePageSpec{
			{
				ID:         artifactStudioPageID,
				Title:      "Artifacts Studio",
				Subtitle:   "Docs · Design · Design System · Slides · Sheets · Whiteboard · Verify",
				Board:      true,
				FullBleed:  true,
				RenderPage: func(sh *Shell) { sh.renderArtifactStudioBoardPage() },
			},
		},
		HandleAction: func(_ context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
			return s.handleArtifactStudioModuleAction(action, payload)
		},
	}
}

func (s *Shell) handleArtifactStudioModuleAction(action string, payload map[string]any) (ModuleActionResult, error) {
	if !s.isArtifactStudioEnabled() {
		return ModuleActionResult{}, errors.New(studioDisabledFallbackMessage)
	}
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
	case "doc_read":
		root, _ := payload["root"].(string)
		state, err := srv.AgentDocRead(root)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{
			OK:   true,
			Data: map[string]any{"doc": state},
		}, nil
	case "doc_write":
		root, _ := payload["root"].(string)
		tabID, _ := payload["tab_id"].(string)
		tabTitle, _ := payload["tab_title"].(string)
		content, _ := payload["content"].(string)
		if strings.TrimSpace(tabID) == "" && strings.TrimSpace(tabTitle) == "" {
			tabID = "main"
		}
		state, err := srv.AgentDocWrite(root, tabID, tabTitle, content)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{
			OK:      true,
			Message: "已更新协作云文档页签",
			Data:    map[string]any{"doc": state},
		}, nil
	case "doc_suggest":
		root, _ := payload["root"].(string)
		tabID, _ := payload["tab_id"].(string)
		anchor, _ := payload["anchor"].(string)
		original, _ := payload["original"].(string)
		replacement, _ := payload["replacement"].(string)
		rationale, _ := payload["rationale"].(string)
		sug, err := srv.AgentDocSuggest(root, tabID, anchor, original, replacement, rationale)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{
			OK:      true,
			Message: "已提交协作云文档修订建议",
			Data:    map[string]any{"suggestion": sug},
		}, nil
	case "doc_export":
		root, _ := payload["root"].(string)
		format, _ := payload["format"].(string)
		tabID, _ := payload["tab_id"].(string)
		outFile, _ := payload["file"].(string)
		path, err := srv.AgentDocExport(root, format, tabID, outFile)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{
			OK:      true,
			Message: path,
			Data:    map[string]any{"file": path},
		}, nil
	case "slides_export":
		root, _ := payload["root"].(string)
		outFile, _ := payload["file"].(string)
		path, err := srv.AgentSlidesExport(root, outFile)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{
			OK:      true,
			Message: path,
			Data:    map[string]any{"file": path},
		}, nil
	default:
		return ModuleActionResult{}, fmt.Errorf("unknown artifact-studio action %q", action)
	}
}

var studioCreateTypes = []struct{ slug, label string }{
	{oabridge.TypeDocs, "+ Docs 云文档"},
	{oabridge.TypeDesign, "+ Design 画布"},
	{oabridge.TypeDesignSystem, "+ Design System"},
	{oabridge.TypeSlides, "+ Slides 演示"},
	{oabridge.TypeSheets, "+ Sheets 表格"},
	{oabridge.TypeCanvas, "+ Canvas 自由画布"},
	{oabridge.TypeWhiteboard, "+ Whiteboard 白板"},
	{oabridge.TypeVerify, "+ Verify 验收"},
}

// createStudioProject makes a new project of type slug and opens it.
func (s *Shell) createStudioProject(sc spatialScope, slug string) {
	base := s.defaultPTYWorkDir()
	if base == "" && s.mem != nil {
		base = filepath.Join(s.mem.Root(), "workspace")
	}
	folder := filepath.Join(base, fmt.Sprintf("%s-%d", slug, time.Now().Unix()%100000))
	curSID := s.activeSessID()
	res, err := s.ArtifactStudioServer().Open(oabridge.OpenRequest{
		Root:      folder,
		Type:      slug,
		Title:     oabridge.StudioTypeTitle(slug),
		SessionID: curSID,
		Create:    true,
	})
	if err != nil {
		s.toast(err.Error())
		return
	}
	s.recordStudioRootSession(res.Root, curSID)
	s.openStudioProject(sc, res.Root)
}

func detectedStudioItems(items []studioGalleryItem) []oabridge.DetectedArtifact {
	out := make([]oabridge.DetectedArtifact, 0, len(items))
	for _, g := range items {
		out = append(out, oabridge.DetectedArtifact{Root: g.Root, Type: g.Type, Title: g.Title})
	}
	return out
}

// filterStudioItems applies the gallery's type filter and search text.
func (s *Shell) filterStudioItems(items []studioGalleryItem, typeFilter string) []studioGalleryItem {
	st := s.studioState()
	q := strings.ToLower(strings.TrimSpace(s.strSig("studio:gallery:q", &st.galleryQuery).Peek()))
	var filtered []studioGalleryItem
	for _, item := range items {
		if typeFilter != "all" && item.Type != typeFilter {
			continue
		}
		sessTitle, _ := s.sessionProvenanceInfo(item.SessionID)
		if q != "" &&
			!strings.Contains(strings.ToLower(item.Title), q) &&
			!strings.Contains(strings.ToLower(item.Root), q) &&
			!strings.Contains(strings.ToLower(sessTitle), q) {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered
}

// renderCompactStudioPage is the page in a card narrower than 768px: the
// project list, or one project full-bleed.
func (s *Shell) renderCompactStudioPage(sc spatialScope, items []studioGalleryItem, selRoot string, showDetail bool, typeFilter string) {
	// A deleted folder must not be opened: Open would create it again.
	if showDetail && selRoot != "" && oabridge.DetectType(selRoot) != "" {
		if res, err := s.ArtifactStudioServer().Open(oabridge.OpenRequest{Root: selRoot}); err == nil {
			s.renderStudioSurface(s.activeSurfaceWindow(), s.activeSurfaceInstanceKey("board.studio"), res, detectedStudioItems(items))
			return
		}
	}
	st := s.studioState()
	creating := sc.get("studio.new", "") == "1"
	ui.Column().Key("studio-compact-list").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0), style.Gap(8),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			s.bindInput("studio:gallery:q", &st.galleryQuery, func(string) { s.invalidate() }).
				Placeholder(s.tr("搜索作品…", "Search projects…")).
				Key("studio-compact-search").Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
			s.consoleTintedBtn("studio-compact-new", s.tr("+ 新建", "+ New"), func() {
				next := "1"
				if creating {
					next = ""
				}
				sc.set("studio.new", next)
			})
		})
		if creating {
			ui.Row().Key("studio-compact-create").Style(style.Width(style.Fill), style.Gap(6), style.Wrap(true), style.NoShrink(true)).Children(func() {
				for _, t := range studioCreateTypes {
					t := t
					s.consoleTintedBtn("studio-compact-new-"+t.slug, t.label, func() {
						sc.set("studio.new", "")
						s.createStudioProject(sc, t.slug)
					})
				}
			})
		}
		types := []string{"all", oabridge.TypeDocs, oabridge.TypeDesign, oabridge.TypeDesignSystem, oabridge.TypeSheets, oabridge.TypeSlides, oabridge.TypeCanvas, oabridge.TypeWhiteboard, oabridge.TypeVerify}
		active := 0
		for i, t := range types {
			if t == typeFilter {
				active = i
			}
		}
		s.consoleFilterChips("studio-compact-filter", []string{
			s.tr("全部", "All"), "Docs", "Design", "Design System", "Sheets", "Slides", "Canvas", "Whiteboard", "Verify",
		}, active, func(i int) {
			st.mu.Lock()
			st.galleryTypeFilter = types[i]
			st.mu.Unlock()
			s.invalidate()
		})
		filtered := s.filterStudioItems(items, typeFilter)
		if len(filtered) == 0 {
			fine(s.tr("没有匹配的工坊作品。", "No matching Studio projects."))
			return
		}
		ui.ScrollView().Key("studio-compact-scroll").TrackScroll(s.consoleScrollState(sc.scrollKey("studio:compact"))).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Padding(0, 0, 12, 0)).Children(func() {
				for _, item := range filtered {
					item := item
					meta := oabridge.StudioTypeTitle(item.Type)
					if ts := formatArtifactShortTime(item.UpdatedAt); ts != "" {
						meta += " · " + ts
					}
					// Not every project is open yet, so name it by its folder.
					peelID := spatialStudio + ":" + item.Type + ":" + item.Root
					s.compactGalleryRow("studio-compact-"+item.Root, lucide.Blocks(), item.Title, meta, peelID, func() {
						s.openStudioProject(sc, item.Root)
					})
				}
			})
		})
	})
}

func (s *Shell) renderArtifactStudioBoardPage() {
	lk := curLook()
	accent := s.consoleAccent()
	srv := s.ArtifactStudioServer()
	galleryItems := s.allStudioGalleryItems(srv)

	st := s.studioState()
	st.mu.Lock()
	selRoot := st.boardRoot
	detailOpen := st.boardDetailOpen
	galleryForced := st.boardGalleryForced
	typeFilter := st.galleryTypeFilter
	st.mu.Unlock()
	if typeFilter == "" {
		typeFilter = "all"
	}
	if selRoot == "" && len(galleryItems) > 0 {
		selRoot = galleryItems[0].Root
	}
	showDetail := len(galleryItems) > 0 && !galleryForced && (detailOpen || len(galleryItems) == 1)
	sc := s.captureSpatialScope()
	if own, ok := sc.local("studio.item"); ok {
		selRoot, showDetail = own, own != ""
	}
	if sc.compact {
		s.renderCompactStudioPage(sc, galleryItems, selRoot, showDetail, typeFilter)
		return
	}

	ui.Column().Key("studio-board-page").Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Padding(12, 16, 14, 16), style.Gap(10), style.Background(lk.Canvas),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true), style.NoShrink(true)).Children(func() {
			ui.Text("Artifacts Studio").Style(
				style.Font(theme.Display), style.FontSize(lk.Type.Title),
				style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true),
			)
			s.consolePill(fmt.Sprintf(s.tr("%d 个作品", "%d projects"), len(galleryItems)), theme.SurfaceContainer, theme.Ink2)
			ui.Text("Docs · Design · Design System · Slides · Sheets · Canvas · Whiteboard · Verify").Style(
				style.FontSize(12), style.TextColor(theme.Ink3), style.SingleLine(true),
			)
			ui.Spacer()
			s.consoleQuietBtn("studio-pg-back", s.tr("← 返回模块", "← Modules"), func() {
				s.openExtensionsTab("modules")
			})
		})

		// Quick create bar for all studio types
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true), style.NoShrink(true)).Children(func() {
			ui.Text(s.tr("新建作品：", "New:")).Style(
				style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2),
			)
			for _, t := range studioCreateTypes {
				t := t
				s.consoleTintedBtn("studio-new-"+t.slug, t.label, func() { s.createStudioProject(sc, t.slug) })
			}
		})

		if showDetail && selRoot != "" {
			// Pass SessionID: "" when viewing from Board so we preserve the artifact's original creating SessionID!
			if res, err := srv.Open(oabridge.OpenRequest{Root: selRoot}); err == nil {
				ui.Box().Style(
					style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
					style.Radius(12), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Overflow(style.Clip),
				).Children(func() {
					s.renderStudioSurface(s.activeSurfaceWindow(), s.activeSurfaceInstanceKey("board.studio"), res, detectedStudioItems(galleryItems))
				})
				return
			}
		}

		if len(galleryItems) == 0 {
			emptyState(s.tr("点击上方按钮，或在对话中让 Agent 创建 Docs / Design / Slides / Sheets / Canvas / Whiteboard / Verify 产物。", "Click a button above or ask the Agent to create a Docs, Design, Slides, Sheets, Canvas, Whiteboard, or Verify artifact."))
			return
		}

		// Search & Type Filter Bar
		ui.Row().Key("studio-gallery-filter-bar").Style(
			style.Width(style.Fill), style.Gap(8), style.Align(style.Center), style.Wrap(true), style.NoShrink(true),
		).Children(func() {
			s.bindInput("studio:gallery:q", &st.galleryQuery, func(string) { s.invalidate() }).
				Placeholder(s.tr("搜索作品标题、目录或来源会话…", "Search Studio projects or origin session…")).
				Key("studio-gallery-search").Style(style.Width(270), s.consoleInputStyle())

			sgTabStrip("studio-gallery-type", []sgTab{
				{ID: "all", Label: s.tr("全部", "All")},
				{ID: oabridge.TypeDocs, Label: "Docs"},
				{ID: oabridge.TypeDesign, Label: "Design"},
				{ID: oabridge.TypeDesignSystem, Label: "Design System"},
				{ID: oabridge.TypeSheets, Label: "Sheets"},
				{ID: oabridge.TypeSlides, Label: "Slides"},
				{ID: oabridge.TypeCanvas, Label: "Canvas"},
				{ID: oabridge.TypeWhiteboard, Label: "Whiteboard"},
				{ID: oabridge.TypeVerify, Label: "Verify"},
			}, typeFilter, false, func(next string) {
				st.mu.Lock()
				st.galleryTypeFilter = next
				st.mu.Unlock()
				s.invalidate()
			})
		})

		filtered := s.filterStudioItems(galleryItems, typeFilter)

		ui.ScrollView().Key("studio-gallery-scroll").TrackScroll(s.consoleScrollState("studio:gallery")).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Padding(2, 2, 16, 2)).Children(func() {
				if len(filtered) == 0 {
					ui.Text(s.tr("没有匹配的工坊作品。", "No matching Studio projects.")).Style(
						style.FontSize(12.5), style.TextColor(theme.Ink3), style.Padding(18, 4),
					)
					return
				}
				for _, item := range filtered {
					item := item
					sessTitle, hasSess := s.sessionProvenanceInfo(item.SessionID)
					lanInfo, _ := srv.GetLANShare(item.Root)
					cardKey := filepath.Base(item.Root) + "-" + item.Type

					openThis := func() { s.openStudioProject(sc, item.Root) }

					ui.Row().Key("studio-card-"+item.Root).Style(
						style.Width(style.Fill), style.Padding(12, 14), style.Radius(12), style.Gap(12),
						style.Align(style.Center), style.Wrap(true),
						style.Background(theme.SurfaceLowest),
						style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Box().Style(
							style.Width(36), style.Height(36), style.Radius(10),
							style.Background(accent.Container), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
						).Children(func() {
							ui.Icon(lucide.Blocks()).Style(style.FontSize(16), style.TextColor(accent.OnContainer))
						})

						ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(4)).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
								s.consolePill(oabridge.StudioTypeTitle(item.Type), lk.Identity.Container, lk.Identity.OnContainer)
								ui.Text(item.Title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
								if lanInfo.Enabled {
									s.consolePill(s.tr("内网评审中", "LAN Shared"), theme.OkBg, theme.OkFg)
								}
								if pendingCands := s.pendingLoopCandidatesForTarget(item.Root); len(pendingCands) > 0 {
									teal := theme.Seed(theme.SeedTeal)
									s.consolePill(fmt.Sprintf("🔄 %d 项 Loops 待审修订", len(pendingCands)), teal.Container, teal.OnContainer)
								}
							})

							ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
								if hasSess {
									ui.Box().Key("studio-card-sess-"+cardKey).Role(ui.RoleButton).Style(
										style.Padding(2, 7), style.Radius(999), style.Background(theme.SurfaceLow),
										style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
									).Children(func() {
										ui.Text(fmt.Sprintf(s.tr("💬 来源会话：%s ↗", "💬 Session: %s ↗"), sessTitle)).Style(
											style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2),
										)
									}).OnClick(func() {
										if res, oerr := srv.Open(oabridge.OpenRequest{Root: item.Root}); oerr == nil {
											s.OnStudioArtifactOpened(item.SessionID, res)
										}
										s.jumpToOriginSessionOrCreate(item.SessionID, item.Title, "", nil)
									})
								} else {
									ui.Text(s.tr("来源：工作区本地产物", "Origin: Workspace project")).Style(
										style.FontSize(11.5), style.TextColor(theme.Ink3),
									)
								}
								if ts := formatArtifactShortTime(item.UpdatedAt); ts != "" {
									ui.Text(s.tr("更新于 ", "Updated ") + ts).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
								}
								ui.Text(filepath.Base(item.Root)).Style(
									style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3),
								)
							})
						})

						ui.Row().Style(style.Align(style.Center), style.Gap(6), style.NoShrink(true)).Children(func() {
							s.consolePrimaryBtn("studio-card-open-"+cardKey, s.tr("打开编辑", "Open"), openThis)
							s.consoleQuietBtn("studio-card-chat-"+cardKey, s.tr("去对话迭代", "Iterate in Chat"), func() {
								hint := ""
								if !hasSess {
									hint = fmt.Sprintf("请使用 artifact_studio 继续编辑「%s」（root=%s）：", item.Title, item.Root)
								} else if res, oerr := srv.Open(oabridge.OpenRequest{Root: item.Root}); oerr == nil {
									s.OnStudioArtifactOpened(item.SessionID, res)
								}
								s.jumpToOriginSessionOrCreate(item.SessionID, "工坊 · "+item.Title, hint, func(newSID string) {
									s.recordStudioRootSession(item.Root, newSID)
									if res, oerr := srv.Open(oabridge.OpenRequest{Root: item.Root, SessionID: newSID}); oerr == nil {
										s.OnStudioArtifactOpened(newSID, res)
									}
								})
							})
						})
					})
				}
			})
		})
	})
}

var studioSlugDiscardRe = regexp.MustCompile(`[^a-z0-9\p{Han}_-]+`)

func sanitizeStudioDerivedSlug(rawTitle string) string {
	name := strings.TrimSpace(rawTitle)
	if ext := strings.ToLower(filepath.Ext(name)); ext != "" {
		switch ext {
		case ".md", ".markdown", ".docx", ".xlsx", ".csv", ".txt":
			name = strings.TrimSuffix(name, filepath.Ext(name))
		}
	}
	slug := strings.ToLower(strings.TrimSpace(name))
	slug = studioSlugDiscardRe.ReplaceAllString(slug, "-")
	slug = strings.Trim(slug, "-")
	if slug == "" {
		slug = "artifact"
	}
	if rs := []rune(slug); len(rs) > 32 {
		slug = strings.Trim(string(rs[:32]), "-")
	}
	if slug == "" {
		slug = "artifact"
	}
	return slug
}

func allocateDerivedStudioFolder(baseDir, rawTitle string) string {
	slug := sanitizeStudioDerivedSlug(rawTitle)
	candidate := filepath.Join(baseDir, "studio-"+slug)
	if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
		return candidate
	}
	for i := 2; i < 1000; i++ {
		next := filepath.Join(baseDir, fmt.Sprintf("studio-%s-%d", slug, i))
		if _, err := os.Stat(next); errors.Is(err, os.ErrNotExist) {
			return next
		}
	}
	return filepath.Join(baseDir, "studio-"+slug+"-copy")
}

func (s *Shell) studioBaseWorkDirForDoc(sid string, d *artifactDocState) string {
	if rec := s.sessionByID(sid); rec != nil {
		if wt := strings.TrimSpace(rec.WorktreePath); wt != "" {
			return wt
		}
		if wd := strings.TrimSpace(rec.WorkDir); wd != "" {
			return wd
		}
		if awd := strings.TrimSpace(s.ActiveWorkDir(rec)); awd != "" {
			return awd
		}
	}
	if d != nil {
		if r := strings.TrimSpace(d.root); r != "" {
			return r
		}
		if wp := strings.TrimSpace(d.meta.WorkingPath); wp != "" {
			return filepath.Dir(wp)
		}
	}
	if pty := strings.TrimSpace(s.defaultPTYWorkDir()); pty != "" {
		return pty
	}
	if s.mem != nil && strings.TrimSpace(s.mem.Root()) != "" {
		return filepath.Join(s.mem.Root(), "workspace")
	}
	return os.TempDir()
}

func studioCellValue(c formats.Cell, fromCSV bool) any {
	if f := strings.TrimSpace(c.Formula); f != "" && f != "[shared formula]" {
		return "=" + strings.TrimPrefix(f, "=")
	}
	disp := c.Display
	raw := strings.TrimSpace(c.Raw)
	if c.Kind == formats.KindEmpty || (raw == "" && disp == "") {
		return nil
	}
	switch c.Kind {
	case formats.KindBool:
		return strings.EqualFold(raw, "true") || raw == "1" || strings.EqualFold(strings.TrimSpace(disp), "true")
	case formats.KindNumber:
		if v, err := strconv.ParseFloat(raw, 64); err == nil {
			return v
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(disp), 64); err == nil {
			return v
		}
	}
	if fromCSV {
		trimmed := strings.TrimSpace(disp)
		if trimmed == "" {
			return nil
		}
		if strings.HasPrefix(trimmed, "=") && len(trimmed) > 1 {
			return trimmed
		}
		if !(len(trimmed) > 1 && trimmed[0] == '0' && trimmed[1] != '.') {
			if v, err := strconv.ParseFloat(trimmed, 64); err == nil {
				return v
			}
		}
	}
	return disp
}

func tableDataToStudioRows(t formats.TableData, fromCSV bool) [][]any {
	maxCols := 0
	var rawRows [][]any
	if len(t.Cells) > 0 {
		for _, row := range t.Cells {
			lastNonEmpty := -1
			converted := make([]any, len(row))
			for j, cell := range row {
				v := studioCellValue(cell, fromCSV)
				converted[j] = v
				if v != nil {
					lastNonEmpty = j
				}
			}
			if lastNonEmpty >= 0 {
				converted = converted[:lastNonEmpty+1]
				if len(converted) > maxCols {
					maxCols = len(converted)
				}
			} else {
				converted = nil
			}
			rawRows = append(rawRows, converted)
		}
	} else {
		for _, row := range t.Rows {
			lastNonEmpty := -1
			converted := make([]any, len(row))
			for j, txt := range row {
				v := studioCellValue(formats.Cell{Display: txt, Raw: txt, Kind: formats.KindString}, fromCSV)
				converted[j] = v
				if v != nil {
					lastNonEmpty = j
				}
			}
			if lastNonEmpty >= 0 {
				converted = converted[:lastNonEmpty+1]
				if len(converted) > maxCols {
					maxCols = len(converted)
				}
			} else {
				converted = nil
			}
			rawRows = append(rawRows, converted)
		}
	}
	for len(rawRows) > 0 && len(rawRows[len(rawRows)-1]) == 0 {
		rawRows = rawRows[:len(rawRows)-1]
	}
	if len(rawRows) == 0 || maxCols == 0 {
		return nil
	}
	rect := make([][]any, len(rawRows))
	for i, r := range rawRows {
		padded := make([]any, maxCols)
		copy(padded, r)
		rect[i] = padded
	}
	return rect
}

func formatDocxRunsMarkdown(p formats.Paragraph) string {
	if len(p.Runs) == 0 {
		return strings.TrimSpace(p.Text)
	}
	var sb strings.Builder
	for _, r := range p.Runs {
		txt := r.Text
		if txt == "" {
			continue
		}
		switch {
		case r.Code:
			sb.WriteString("`" + txt + "`")
		case r.Bold && r.Italic:
			sb.WriteString("***" + txt + "***")
		case r.Bold:
			sb.WriteString("**" + txt + "**")
		case r.Italic:
			sb.WriteString("*" + txt + "*")
		default:
			sb.WriteString(txt)
		}
	}
	out := strings.TrimSpace(sb.String())
	if out == "" {
		return strings.TrimSpace(p.Text)
	}
	return out
}

func renderDocxParagraphMarkdown(p formats.Paragraph) string {
	body := formatDocxRunsMarkdown(p)
	if body == "" {
		return ""
	}
	if p.Level >= 1 && p.Level <= 6 {
		return strings.Repeat("#", p.Level) + " " + body
	}
	if p.Code {
		return "```\n" + body + "\n```"
	}
	if p.Quote {
		return "> " + strings.ReplaceAll(body, "\n", "\n> ")
	}
	if p.List {
		indent := strings.Repeat("  ", max(0, p.ListLevel))
		if p.Ordered {
			num := p.Start
			if num <= 0 {
				num = 1
			}
			return fmt.Sprintf("%s%d. %s", indent, num, body)
		}
		return indent + "- " + body
	}
	return body
}

func docxSnapshotToMarkdown(x *artifactSnapshot) string {
	if x == nil {
		return ""
	}
	doc := x.office.document
	if len(doc.Blocks) == 0 && len(doc.Paragraphs) == 0 && len(x.raw) > 0 {
		if parsed, err := formats.ParseDOCX(x.raw); err == nil {
			doc = parsed
		}
	}
	var parts []string
	if len(doc.Blocks) > 0 {
		for _, b := range doc.Blocks {
			if b.Paragraph != nil {
				if line := renderDocxParagraphMarkdown(*b.Paragraph); line != "" {
					parts = append(parts, line)
				}
			} else if b.Table != nil && len(b.Table.Rows) > 0 {
				cols := 0
				for _, tr := range b.Table.Rows {
					if len(tr.Cells) > cols {
						cols = len(tr.Cells)
					}
				}
				if cols == 0 {
					continue
				}
				var tblLines []string
				for rIdx, tr := range b.Table.Rows {
					cells := make([]string, cols)
					for cIdx := 0; cIdx < cols; cIdx++ {
						if cIdx < len(tr.Cells) && tr.Cells[cIdx] != nil {
							var cellParts []string
							for _, cb := range tr.Cells[cIdx].Blocks {
								if cb.Paragraph != nil {
									if t := strings.TrimSpace(formatDocxRunsMarkdown(*cb.Paragraph)); t != "" {
										cellParts = append(cellParts, t)
									}
								}
							}
							cellText := strings.Join(cellParts, " ")
							cellText = strings.ReplaceAll(cellText, "|", `\|`)
							cellText = strings.ReplaceAll(cellText, "\n", " ")
							cells[cIdx] = cellText
						}
					}
					tblLines = append(tblLines, "| "+strings.Join(cells, " | ")+" |")
					if rIdx == 0 {
						seps := make([]string, cols)
						for i := range seps {
							seps[i] = "---"
						}
						tblLines = append(tblLines, "| "+strings.Join(seps, " | ")+" |")
					}
				}
				parts = append(parts, strings.Join(tblLines, "\n"))
			}
		}
	} else if len(doc.Paragraphs) > 0 {
		for _, p := range doc.Paragraphs {
			if line := renderDocxParagraphMarkdown(p); line != "" {
				parts = append(parts, line)
			}
		}
	} else if strings.TrimSpace(doc.Text) != "" {
		parts = append(parts, strings.TrimSpace(doc.Text))
	}
	return strings.Join(parts, "\n\n")
}

// promoteSingleArtifactToStudio performs a one-way, non-destructive upgrade of a
// single-file native Artifact (`.md`, `.docx`, `.xlsx`, `.csv`) into a separate
// `<sessionWorkspace>/studio-<sanitizedTitle>/` Studio project folder, leaving the
// original single file and its SQLite Revision chain 100% untouched.
func (s *Shell) promoteSingleArtifactToStudio(d *artifactDocState) error {
	if s == nil || d == nil {
		return errors.New("artifact document unavailable")
	}
	if !s.isArtifactStudioEnabled() {
		return errors.New(studioDisabledFallbackMessage)
	}
	sid := strings.TrimSpace(d.session)
	if sid == "" {
		sid = s.activeSessID()
	}
	title := strings.TrimSpace(d.meta.Title)
	if title == "" && d.relative != "" {
		title = filepath.Base(d.relative)
	}
	if title == "" {
		title = "未命名产物"
	}
	baseDir := s.studioBaseWorkDirForDoc(sid, d)
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return err
	}
	targetRoot := allocateDerivedStudioFolder(baseDir, title)
	x := d.current()
	srv := s.ArtifactStudioServer()

	switch d.kind {
	case "csv", "xlsx":
		openRes, err := srv.Open(oabridge.OpenRequest{
			Root:      targetRoot,
			Type:      oabridge.TypeSheets,
			Title:     title,
			SessionID: sid,
			Create:    true,
		})
		if err != nil {
			return err
		}
		var tables []formats.TableData
		fromCSV := d.kind == "csv"
		if fromCSV {
			var raw []byte
			if x.buffer != nil {
				raw = []byte(x.buffer.String())
			} else {
				raw = x.raw
			}
			if td, perr := formats.ParseCSV(raw); perr == nil {
				td.Name = "Sheet1"
				tables = []formats.TableData{td}
			}
		} else {
			if len(x.raw) > 0 {
				impDir := filepath.Join(openRes.Root, "sheet", "imports")
				if mkErr := os.MkdirAll(impDir, 0o755); mkErr == nil {
					impName := filepath.Base(title)
					if !strings.HasSuffix(strings.ToLower(impName), ".xlsx") {
						impName += ".xlsx"
					}
					_ = os.WriteFile(filepath.Join(impDir, impName), x.raw, 0o644)
				}
			}
			if x.office.err == nil && len(x.office.sheets) > 0 {
				tables = x.office.sheets
			} else if wb, perr := formats.ParseXLSX(x.raw); perr == nil {
				tables = wb.Sheets
			}
		}
		if len(tables) > 0 {
			initState, rerr := srv.AgentSheetRead(openRes.Root, map[string]any{"kind": "readSheets"}, nil)
			baseRev := 1
			if rerr == nil {
				switch rv := initState["revision"].(type) {
				case int:
					baseRev = rv
				case float64:
					baseRev = int(rv)
				}
			}
			var edits []any
			usedNames := map[string]bool{"Sheet1": true}
			for i, tbl := range tables {
				sheetName := strings.TrimSpace(tbl.Name)
				if sheetName == "" {
					if i == 0 {
						sheetName = "Sheet1"
					} else {
						sheetName = fmt.Sprintf("Sheet%d", i+1)
					}
				}
				if i == 0 && sheetName != "Sheet1" {
					if !usedNames[sheetName] {
						edits = append(edits, map[string]any{"kind": "addSheet", "name": sheetName})
						usedNames[sheetName] = true
					}
				} else if i > 0 {
					if usedNames[sheetName] {
						sheetName = fmt.Sprintf("%s_%d", sheetName, i+1)
					}
					usedNames[sheetName] = true
					edits = append(edits, map[string]any{"kind": "addSheet", "name": sheetName})
				}
				if rows := tableDataToStudioRows(tbl, fromCSV); len(rows) > 0 {
					edits = append(edits, map[string]any{
						"kind":    "writeCells",
						"sheet":   sheetName,
						"topLeft": "A1",
						"rows":    rows,
					})
				}
			}
			if len(edits) > 0 {
				if _, uerr := srv.AgentSheetUpdate(openRes.Root, map[string]any{
					"kind":  "applyEdits",
					"base":  baseRev,
					"edits": edits,
				}); uerr != nil {
					return fmt.Errorf("studio sheet import failed: %w", uerr)
				}
			}
		}
		s.OnStudioArtifactOpened(s.activeSessID(), openRes)
		return nil

	case "markdown", "docx":
		openRes, err := srv.Open(oabridge.OpenRequest{
			Root:      targetRoot,
			Type:      oabridge.TypeDocs,
			Title:     title,
			SessionID: sid,
			Create:    true,
		})
		if err != nil {
			return err
		}
		if d.kind == "markdown" {
			var md string
			if x.buffer != nil {
				md = x.buffer.String()
			} else {
				md = string(x.raw)
			}
			if _, werr := srv.AgentDocWrite(openRes.Root, "main", "正文", md); werr != nil {
				return werr
			}
		} else {
			importedNonEmpty := false
			if len(x.raw) > 0 {
				if tabID, rawState, ierr := srv.AgentDocImportDOCX(openRes.Root, title, x.raw); ierr == nil {
					if rawJSON, merr := json.Marshal(rawState); merr == nil {
						var parsed struct {
							Tabs []struct {
								ID      string `json:"id"`
								Content string `json:"content"`
							} `json:"tabs"`
						}
						if json.Unmarshal(rawJSON, &parsed) == nil {
							for _, tb := range parsed.Tabs {
								if tb.ID == tabID && strings.TrimSpace(tb.Content) != "" {
									importedNonEmpty = true
									break
								}
							}
						}
					}
					if importedNonEmpty && tabID != "" && tabID != "main" {
						if art, ok := srv.GetByRoot(openRes.Root); ok && art != nil && art.Doc != nil {
							_, _ = art.Doc.DeleteTab("main")
						}
					}
				}
			}
			if !importedNonEmpty {
				md := docxSnapshotToMarkdown(x)
				if _, werr := srv.AgentDocWrite(openRes.Root, "main", "正文", md); werr != nil {
					return werr
				}
			}
		}
		s.OnStudioArtifactOpened(s.activeSessID(), openRes)
		return nil

	default:
		return fmt.Errorf("artifact kind %q does not support Studio promotion", d.kind)
	}
}
