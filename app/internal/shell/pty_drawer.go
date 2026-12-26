package shell

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/mcpserver"
	"agentlite/internal/termhost"
	"agentlite/internal/theme"
)

const (
	ptyTabLive  = "pty"
	ptyTabTrace = "trace"
)

type ptyTabEntry struct {
	key string
	num int
}

type ptySizePair struct {
	cols int
	rows int
}

// ptyDrawerState holds per-*Shell interactive terminal sessions and drawer
// UI state via a package-level map (merge-safe: zero edits to shell.go).
//
// The sessions are internal/termhost's: a Ghostty terminal each, shown with
// terminal.View, when libghostty-vt loads and the app has windows, and the
// ptyterm line buffer otherwise (tests, headless runs). sessions mirrors the
// host's tabs for the drawer's own lookups.
type ptyDrawerState struct {
	mu           sync.Mutex
	host         *termhost.Host
	sessions     map[string]*termhost.Session
	lastErrs     map[string]string
	lastSize     map[string]ptySizePair
	tabs         map[string][]ptyTabEntry // workbench sessID -> ordered PTY tabs
	activeTabKey map[string]string        // workbench sessID -> active tab key
	tabSeq       map[string]int           // workbench sessID -> monotonic tab counter
	activeTab    string                   // "pty" | "trace"
	cmdDraft     string
	wantFocus    bool
	outRev       *ui.Signal[uint64]
	updPending   atomic.Bool // an outRev bump is queued for the main thread
	lastSessID   string      // the workbench session the drawer showed last
	findOpen     bool
	findDraft    string
	findInfo     *ui.Signal[string] // the find bar's "2/5"
}

var (
	ptyExtMu  sync.Mutex
	ptyExtMap = map[*Shell]*ptyDrawerState{}
)

func ptyExt(s *Shell) *ptyDrawerState {
	ptyExtMu.Lock()
	defer ptyExtMu.Unlock()
	if st, ok := ptyExtMap[s]; ok {
		return st
	}
	st := &ptyDrawerState{
		sessions:     map[string]*termhost.Session{},
		lastErrs:     map[string]string{},
		lastSize:     map[string]ptySizePair{},
		tabs:         map[string][]ptyTabEntry{},
		activeTabKey: map[string]string{},
		tabSeq:       map[string]int{},
		activeTab:    ptyTabLive,
		outRev:       ui.NewSignal[uint64](0),
		findInfo:     ui.NewSignal(""),
	}
	ptyExtMap[s] = st
	return st
}

// hostFor returns the terminal host, made on first use. Without windows
// (tests, headless runs) nothing draws a terminal.View, so the host falls
// back to ptyterm line buffers, which the drawer lists as text.
func (st *ptyDrawerState) hostFor(s *Shell) *termhost.Host {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.host == nil {
		st.host = termhost.New(termhost.Options{
			ForceFallback: s.panel == nil,
			// Output, a title, a new directory, an exit: the header and the
			// fallback's lines follow st.outRev alone, never a full rebuild.
			OnUpdate: func(string) { st.scheduleOutRev(s) },
			OnSearch: func(_ string, status terminal.SearchStatus) {
				st.findInfo.Set(ptyFindLabel(s, status))
			},
		})
	}
	return st.host
}

// scheduleOutRev bumps st.outRev on the main thread, once for the updates
// that come before it runs. It is safe from any goroutine.
func (st *ptyDrawerState) scheduleOutRev(s *Shell) {
	if st.updPending.CompareAndSwap(false, true) {
		s.onMainNoInv(func() {
			st.updPending.Store(false)
			st.bumpOutRev()
		})
	}
}

// ptyFindLabel is the find bar's count of matches: "2/5", with "+" while
// the scrollback is still searched.
func ptyFindLabel(s *Shell, status terminal.SearchStatus) string {
	switch {
	case status.Text == "":
		return ""
	case status.Total == 0 && status.Searching:
		return "…"
	case status.Total == 0:
		return s.tr("无结果", "No results")
	}
	label := fmt.Sprintf("%d/%d", status.Selected, status.Total)
	if status.Searching {
		label += "+"
	}
	return label
}

func (st *ptyDrawerState) bumpOutRev() {
	if st == nil || st.outRev == nil {
		return
	}
	st.outRev.Set(st.outRev.Peek() + 1)
}

func (st *ptyDrawerState) setWantFocus(v bool) {
	if st == nil {
		return
	}
	st.mu.Lock()
	st.wantFocus = v
	st.mu.Unlock()
}

func (st *ptyDrawerState) wantsFocus() bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.wantFocus
}

func (st *ptyDrawerState) errForLocked(key string) string {
	if st.lastErrs == nil {
		return ""
	}
	return st.lastErrs[key]
}

func (st *ptyDrawerState) setErrLocked(key, msg string) {
	if st.lastErrs == nil {
		st.lastErrs = map[string]string{}
	}
	if msg == "" {
		delete(st.lastErrs, key)
		return
	}
	st.lastErrs[key] = msg
}

func (st *ptyDrawerState) ensureTabsLocked(sessID string) ([]ptyTabEntry, string) {
	id := normalizePTYSessID(sessID)
	list := st.tabs[id]
	if len(list) == 0 {
		list = []ptyTabEntry{{key: id, num: 1}}
		st.tabs[id] = list
		if st.tabSeq[id] < 1 {
			st.tabSeq[id] = 1
		}
	}
	active := st.activeTabKey[id]
	found := false
	for _, tb := range list {
		if tb.key == active {
			found = true
			break
		}
	}
	if !found {
		active = list[0].key
		st.activeTabKey[id] = active
	}
	return append([]ptyTabEntry(nil), list...), active
}

func (s *Shell) addPTYTab(sessID string) string {
	id := normalizePTYSessID(sessID)
	st := ptyExt(s)
	st.mu.Lock()
	list, _ := st.ensureTabsLocked(id)
	st.tabSeq[id]++
	num := st.tabSeq[id]
	tabKey := fmt.Sprintf("%s#t%d", id, num)
	list = append(list, ptyTabEntry{key: tabKey, num: num})
	st.tabs[id] = list
	st.activeTabKey[id] = tabKey
	st.activeTab = ptyTabLive
	st.mu.Unlock()
	_, _ = s.ensureSessionPTY(tabKey, "")
	s.invalidate()
	return tabKey
}

func (s *Shell) closePTYTab(sessID, tabKey string) {
	id := normalizePTYSessID(sessID)
	st := ptyExt(s)
	st.mu.Lock()
	list, active := st.ensureTabsLocked(id)
	if len(list) <= 1 {
		st.mu.Unlock()
		return
	}
	next := make([]ptyTabEntry, 0, len(list)-1)
	for _, tb := range list {
		if tb.key != tabKey {
			next = append(next, tb)
		}
	}
	st.tabs[id] = next
	if active == tabKey && len(next) > 0 {
		st.activeTabKey[id] = next[len(next)-1].key
	}
	st.mu.Unlock()
	s.closePTYFind(tabKey)
	s.closeSessionPTY(tabKey)
	s.invalidate()
}

func normalizePTYSessID(sessID string) string {
	sessID = strings.TrimSpace(sessID)
	if sessID == "" {
		return mainSessionID
	}
	return sessID
}

func (s *Shell) currentPTYSessID() string {
	return normalizePTYSessID(s.sess.activeID)
}

func (s *Shell) defaultPTYWorkDir() string {
	if rec := s.activeSession(); rec != nil {
		if wd := s.wbEffectiveWorkDir(rec); wd != "" {
			if fi, err := os.Stat(wd); err == nil && fi.IsDir() {
				return wd
			}
		}
	}
	if s.mem != nil {
		if sd, err := s.mem.SessionDir(mainSessionID); err == nil && strings.TrimSpace(sd) != "" {
			if fi, err := os.Stat(sd); err == nil && fi.IsDir() {
				return sd
			}
		}
		if root := strings.TrimSpace(s.mem.Root()); root != "" {
			if fi, err := os.Stat(root); err == nil && fi.IsDir() {
				return root
			}
		}
	}
	if wd, err := os.Getwd(); err == nil && wd != "" {
		return wd
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home
	}
	return "/"
}

// ensureSessionPTY returns the running terminal session of sessID, starting
// a shell in cwd when the tab has none or its shell has exited. Output
// reaches the UI through the host's OnUpdate -> st.outRev, so the command
// input never loses focus while output streams. Main thread.
func (s *Shell) ensureSessionPTY(sessID, cwd string) (*termhost.Session, error) {
	st := ptyExt(s)
	workDir := strings.TrimSpace(cwd)
	if workDir == "" {
		st.mu.Lock()
		existing := st.sessions[normalizePTYSessID(sessID)]
		st.mu.Unlock()
		if existing == nil || !existing.Running() {
			workDir = s.defaultPTYWorkDir()
		}
	}
	sess, err := s.spawnSessionPTY(sessID, workDir)
	st.bumpOutRev()
	return sess, err
}

// spawnSessionPTY is ensureSessionPTY without the UI: it touches no shell
// state but the drawer's own, under its lock, so the shared-terminal tools
// call it from their goroutines. An empty workDir is the home directory.
func (s *Shell) spawnSessionPTY(sessID, workDir string) (*termhost.Session, error) {
	id := normalizePTYSessID(sessID)
	st := ptyExt(s)

	st.mu.Lock()
	if existing := st.sessions[id]; existing != nil && existing.Running() {
		st.mu.Unlock()
		return existing, nil
	}
	st.mu.Unlock()

	// The host replaces an exited session, and settles two callers
	// starting the same tab on one.
	sess, err := st.hostFor(s).Ensure(id, workDir)
	st.mu.Lock()
	defer st.mu.Unlock()
	if err != nil {
		st.setErrLocked(id, err.Error())
		return nil, err
	}
	if st.sessions[id] != sess {
		st.sessions[id] = sess
		delete(st.lastSize, id)
	}
	st.setErrLocked(id, "")
	return sess, nil
}

func (s *Shell) resizeSessionPTY(tabKey string, cols, rows int) {
	if cols < 20 {
		cols = 20
	}
	if rows < 6 {
		rows = 6
	}
	id := normalizePTYSessID(tabKey)
	st := ptyExt(s)
	st.mu.Lock()
	sess := st.sessions[id]
	prev := st.lastSize[id]
	if sess == nil || !sess.Running() || (prev.cols == cols && prev.rows == rows) {
		st.mu.Unlock()
		return
	}
	st.lastSize[id] = ptySizePair{cols: cols, rows: rows}
	st.mu.Unlock()
	// A Ghostty terminal takes the size of its view; this sizes the fallback.
	_ = sess.Resize(cols, rows)
}

// sendPTYCommand sends raw text (or a bare "\r" when raw is empty) to the
// active live PTY tab. If the shell has exited, it does NOT auto-restart it.
func (s *Shell) sendPTYCommand(tabKey, raw string) error {
	id := normalizePTYSessID(tabKey)
	st := ptyExt(s)

	st.mu.Lock()
	cur := st.sessions[id]
	st.mu.Unlock()

	if cur == nil {
		var err error
		cur, err = s.ensureSessionPTY(id, "")
		if err != nil {
			return err
		}
		// The drawer was drawn without a session: draw its terminal.
		s.invalidate()
	}
	if !cur.Running() {
		msg := s.tr("终端会话已结束，请点击「重启」开启新 Shell", "Terminal session exited — click Restart")
		st.mu.Lock()
		st.setErrLocked(id, "")
		st.mu.Unlock()
		s.wbNotify(msg)
		st.bumpOutRev()
		return termhost.ErrClosed
	}

	line := strings.TrimRight(raw, "\r\n")
	var err error
	if line == "" {
		err = cur.Write([]byte("\r"))
	} else {
		err = cur.SendLine(line)
	}
	if err != nil {
		st.mu.Lock()
		st.setErrLocked(id, err.Error())
		st.mu.Unlock()
		st.bumpOutRev()
		return err
	}
	st.bumpOutRev()
	return nil
}

// closeSessionPTY terminates and removes the PTY session associated with sessID.
func (s *Shell) closeSessionPTY(sessID string) {
	id := normalizePTYSessID(sessID)
	st := ptyExt(s)

	st.mu.Lock()
	sess := st.sessions[id]
	host := st.host
	delete(st.sessions, id)
	delete(st.lastErrs, id)
	delete(st.lastSize, id)
	st.mu.Unlock()

	if host != nil {
		host.Close(id)
	}
	if sess != nil {
		_ = sess.Close()
	}
}

// closeAllPTYTabsForSession closes all PTY tabs associated with a workbench session.
func (s *Shell) closeAllPTYTabsForSession(sessID string) {
	id := normalizePTYSessID(sessID)
	st := ptyExt(s)
	st.mu.Lock()
	tabs := append([]ptyTabEntry(nil), st.tabs[id]...)
	delete(st.tabs, id)
	delete(st.activeTabKey, id)
	delete(st.tabSeq, id)
	st.mu.Unlock()
	if len(tabs) == 0 {
		s.closeSessionPTY(id)
		return
	}
	for _, tb := range tabs {
		s.closeSessionPTY(tb.key)
	}
}

// closeAllPTYSessions cleanly terminates every live PTY session owned by s so
// zero child shells or reader goroutines leak on shutdown or test cleanup.
func (s *Shell) closeAllPTYSessions() {
	ptyExtMu.Lock()
	st, ok := ptyExtMap[s]
	ptyExtMu.Unlock()
	if !ok || st == nil {
		return
	}

	st.mu.Lock()
	host := st.host
	list := make([]*termhost.Session, 0, len(st.sessions))
	for id, sess := range st.sessions {
		if sess != nil {
			list = append(list, sess)
		}
		delete(st.sessions, id)
	}
	st.findOpen = false
	clear(st.lastErrs)
	clear(st.lastSize)
	clear(st.tabs)
	clear(st.activeTabKey)
	clear(st.tabSeq)
	st.mu.Unlock()

	if host != nil {
		host.CloseAll()
	}
	for _, sess := range list {
		_ = sess.Close()
	}
}

// CloseAllPTYSessions is the exported shutdown hook for closing all PTY sessions.
func (s *Shell) CloseAllPTYSessions() {
	s.closeAllPTYSessions()
}

func (s *Shell) restartSessionPTY(sessID, cwd string) (*termhost.Session, error) {
	id := normalizePTYSessID(sessID)
	st := ptyExt(s)
	if strings.TrimSpace(cwd) == "" {
		st.mu.Lock()
		if cur := st.sessions[id]; cur != nil {
			cwd = cur.Cwd()
		}
		st.mu.Unlock()
	}
	s.closePTYFind(id)
	s.closeSessionPTY(id)
	sess, err := s.ensureSessionPTY(id, cwd)
	st.bumpOutRev()
	s.invalidate()
	return sess, err
}

// clearPTYOutput clears what the tab shows: a Ghostty terminal's scrollback
// and screen above its prompt (terminal.Terminal.ClearScreen), or the
// fallback's lines so far. Neither sends the foreground program anything.
func (s *Shell) clearPTYOutput(sessID string) {
	id := normalizePTYSessID(sessID)
	st := ptyExt(s)
	st.mu.Lock()
	sess := st.sessions[id]
	st.mu.Unlock()
	if sess == nil {
		return
	}
	sess.Clear()
	st.bumpOutRev()
}

// visiblePTYLines returns the last maxLines lines the session shows since
// it was cleared.
func (s *Shell) visiblePTYLines(sessID string, sess *termhost.Session, maxLines int) []string {
	if sess == nil {
		return nil
	}
	return sess.VisibleLines(maxLines)
}

// closePTYFind ends the search of the tab's terminal and hides the find bar.
func (s *Shell) closePTYFind(tabKey string) {
	st := ptyExt(s)
	st.mu.Lock()
	sess := st.sessions[normalizePTYSessID(tabKey)]
	st.findOpen = false
	st.mu.Unlock()
	if sess != nil && sess.Terminal() != nil {
		sess.Terminal().EndSearch()
	}
}

func shortenPTYPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+"/") {
			return "~" + strings.TrimPrefix(p, home)
		}
	}
	return p
}

// consolePTYTerminalDrawer renders the Quiet M3E Bright dual-tab bottom drawer:
//   - "交互终端" (Live PTY): the tab's terminal + multi-tab + find + command bar.
//     A Ghostty session mounts terminal.View itself: full-screen programs
//     (vim, htop, claude, codex), 24-bit color, wide CJK glyphs, Cmd+V image
//     paste, Cmd+click links and Option+click on the prompt are the view's.
//     A fallback session lists its lines in a ScrollView.
//   - "执行日志" (Trace): delegates to traceLogsView()
func (s *Shell) consolePTYTerminalDrawer(height float32, traceLogsView func()) {
	if height <= 0 {
		height = 220
	}
	st := ptyExt(s)
	accent := s.consoleAccent()
	sessID := s.currentPTYSessID()

	st.mu.Lock()
	if st.activeTab != ptyTabLive && st.activeTab != ptyTabTrace {
		st.activeTab = ptyTabLive
	}
	activeTab := st.activeTab
	tabs, activeKey := st.ensureTabsLocked(sessID)
	sess := st.sessions[activeKey]
	lastErr := st.errForLocked(activeKey)
	st.lastSessID = sessID
	findOpen := st.findOpen
	st.mu.Unlock()

	// The terminal's colors follow Agent Lite's skin, not the window's.
	st.hostFor(s).SetDark(theme.IsDark())

	// Only auto-spawn on first open when sess == nil! Once a shell exits
	// (sess != nil && !sess.Running()), stay in Exited state until user clicks Restart.
	if activeTab == ptyTabLive && sess == nil && lastErr == "" {
		if spawned, err := s.ensureSessionPTY(activeKey, ""); err == nil {
			sess = spawned
		}
	}

	// term is the Ghostty terminal to mount, nil for a fallback session.
	var term *terminal.Terminal
	if sess != nil {
		term = sess.Terminal()
	}
	findOpen = findOpen && term != nil && activeTab == ptyTabLive

	cmdSig := s.strSig("pty:cmd", &st.cmdDraft)
	submitCmd := func() {
		raw := cmdSig.Peek()
		if raw == "" && st.cmdDraft != "" {
			raw = st.cmdDraft
		}
		_ = s.sendPTYCommand(activeKey, raw)
		st.cmdDraft = ""
		cmdSig.Set("")
	}

	ui.Column().Key("c-pty-drawer").Style(
		style.Height(height), style.Width(style.Fill),
		style.Background(theme.SurfaceLow), style.NoShrink(true),
	).Children(func() {
		// 1px top border
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		// 32px header strip
		ui.Row().Key("c-pty-header").Style(
			style.Height(32), style.Padding(0, 12), style.Gap(6),
			style.Align(style.Center), style.NoShrink(true),
		).Children(func() {
			// Dual pill tabs ("交互终端" | "执行日志")
			tabPill := func(id, label string) {
				isOn := activeTab == id
				bg := style.Transparent
				fg := theme.Ink2
				fw := style.Weight(500)
				if isOn {
					bg = theme.SecContainer
					fg = theme.OnSecContainer
					fw = 600
				}
				ui.Box().Key("pty-tab-"+id).Style(
					style.Padding(3, 10), style.Radius(999),
					style.Background(bg),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(label).Children(func() {
					ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
				}).OnClick(func() {
					st.mu.Lock()
					st.activeTab = id
					st.mu.Unlock()
					s.invalidate()
				})
			}

			tabPill(ptyTabLive, s.tr("交互终端", "Terminal"))
			tabPill(ptyTabTrace, s.tr("执行日志", "Trace Logs"))

			// Multi-tab PTY switcher + "+" add button (Live PTY mode)
			if activeTab == ptyTabLive {
				ui.Row().Key("pty-subtabs").Style(style.Gap(3), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					if len(tabs) > 1 {
						for _, tb := range tabs {
							tb := tb
							isCur := tb.key == activeKey
							tBg, tFg := style.Transparent, theme.Ink3
							if isCur {
								tBg, tFg = theme.SurfaceContainer, theme.Ink
							}
							tLbl := fmt.Sprintf("#%d", tb.num)
							ui.Row().Key("pty-subtab-"+tb.key).Style(
								style.Padding(2, 6), style.Radius(999), style.Gap(3), style.Align(style.Center),
								style.Background(tBg), style.Hover(style.Background(theme.SurfaceHigh)),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("终端 %d", "Shell %d"), tb.num)).Children(func() {
								ui.Text(tLbl).Style(style.Font(mono), style.FontSize(10.5), style.FontWeight(500), style.TextColor(tFg))
								ui.Box().Key("pty-subtab-x-"+tb.key).Style(
									style.Padding(0, 2), style.Radius(4), style.Hover(style.Background(theme.SurfaceHigh)),
									style.Cursor(style.CursorPointer),
								).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("关闭终端 %d", "Close Shell %d"), tb.num)).Children(func() {
									ui.Text("×").Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
								}).OnClick(func() {
									s.closePTYTab(sessID, tb.key)
								})
							}).OnClick(func() {
								// A search belongs to the tab it was started in.
								s.closePTYFind(activeKey)
								st.mu.Lock()
								st.activeTabKey[sessID] = tb.key
								st.mu.Unlock()
								s.invalidate()
							})
						}
					}
					ui.Box().Key("pty-add-tab").Style(
						style.Width(20), style.Height(20), style.Radius(999),
						style.Align(style.Center), style.Justify(style.Center),
						style.Hover(style.Background(theme.SurfaceHigh)),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(s.tr("新建终端标签", "New Terminal Tab")).Tooltip(s.tr("新建终端标签", "New Terminal Tab")).Children(func() {
						ui.Text("+").Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2))
					}).OnClick(func() {
						s.addPTYTab(sessID)
					})
				})
			}

			// Reactive Cwd + Live/Exited status pill (subscribes to st.outRev only!)
			ui.Dynamic(func() {
				_ = st.outRev.Get()
				st.mu.Lock()
				curSess := st.sessions[activeKey]
				st.mu.Unlock()
				cwdLabel := shortenPTYPath(s.defaultPTYWorkDir())
				running := false
				if curSess != nil {
					if c := shortenPTYPath(curSess.Cwd()); c != "" {
						cwdLabel = c
					}
					running = curSess.Running()
				}
				ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center)).Children(func() {
					if cwdLabel != "" {
						ui.Text(cwdLabel).Key("pty-cwd").Style(
							style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3),
							style.SingleLine(true), style.Grow(1), style.MinWidth(0),
						)
					} else {
						ui.Spacer()
					}
					if activeTab == ptyTabLive {
						stLbl := s.tr("运行中", "Live")
						stBg, stFg := theme.OkBg, theme.OkFg
						if !running {
							stLbl = s.tr("已结束", "Exited")
							stBg, stFg = theme.SurfaceContainer, theme.Ink3
						}
						ui.Box().Key("pty-status").Style(
							style.Padding(1, 7), style.Radius(999), style.Background(stBg), style.NoShrink(true),
						).Children(func() {
							ui.Text(stLbl).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(stFg))
						})
					}
				})
			})

			if activeTab == ptyTabLive {
				headerAct := func(key, label string, onClick func()) {
					ui.Box().Key(key).Style(
						style.Padding(2, 8), style.Radius(999),
						style.Background(style.Transparent),
						style.Hover(style.Background(theme.SurfaceHigh)),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(label).Children(func() {
						ui.Text(label).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2))
					}).OnClick(onClick)
				}

				if term != nil {
					headerAct("pty-find", s.tr("查找", "Find"), func() {
						if findOpen {
							s.closePTYFind(activeKey)
						} else {
							st.mu.Lock()
							st.findOpen = true
							draft := st.findDraft
							st.mu.Unlock()
							st.setWantFocus(false)
							if draft != "" {
								term.Search(draft)
							}
						}
						s.invalidate()
					})
				}
				headerAct("pty-ctrlc", "Ctrl+C", func() {
					st.mu.Lock()
					curSess := st.sessions[activeKey]
					st.mu.Unlock()
					if curSess != nil {
						_ = curSess.Interrupt()
					}
				})
				headerAct("pty-clear", s.tr("清空", "Clear"), func() {
					s.clearPTYOutput(activeKey)
				})
				headerAct("pty-restart", s.tr("重启", "Restart"), func() {
					_, _ = s.restartSessionPTY(activeKey, "")
				})
			} else {
				stLbl := s.tr("空闲 · 就绪", "Idle · Ready")
				stBg, stFg := theme.OkBg, theme.OkFg
				if s.chat.running {
					stLbl = s.tr("运行中", "Running")
					if strings.TrimSpace(s.chat.tool) != "" {
						stLbl = s.tr("运行中 · ", "Running · ") + s.chat.tool
					}
					stBg, stFg = theme.RunBg, theme.RunFg
				}
				ui.Box().Key("wb-term-status").Style(style.Padding(1, 7), style.Radius(999), style.Background(stBg), style.NoShrink(true)).Children(func() {
					ui.Text(stLbl).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(stFg), style.SingleLine(true))
				})
				ui.Box().Key("pty-clear").Style(
					style.Padding(2, 8), style.Radius(999),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("清空日志", "Clear Logs")).Children(func() {
					ui.Text(s.tr("清空日志", "Clear Logs")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2))
				}).OnClick(func() {
					ext := wbExt(s)
					ext.logs = nil
					ext.logsClearedAt = time.Now()
					s.invalidate()
				})
			}

			// Close "×" button
			ui.Box().Key("pty-close").Style(
				style.Width(22), style.Height(22), style.Radius(999),
				style.Align(style.Center), style.Justify(style.Center),
				style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("收起终端", "Close Terminal")).Children(func() {
				ui.Text("×").Style(style.FontSize(13), style.FontWeight(500), style.TextColor(theme.Ink2))
			}).OnClick(func() {
				ptyExt(s).setWantFocus(false)
				s.console.wbTermOpen = false
				s.invalidate()
			})
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		// Tab body
		if activeTab == ptyTabTrace {
			if traceLogsView != nil {
				traceLogsView()
			} else {
				ui.Box().Key("pty-trace-empty").Style(style.Grow(1), style.Padding(12, 14)).Children(func() {
					ui.Text(s.tr("暂无执行日志", "No trace logs yet")).Style(
						style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3),
					)
				})
			}
			return
		}

		// Compact find bar over the terminal (Ghostty sessions only).
		if findOpen {
			s.ptyFindBar(activeKey, term)
		}

		// Live terminal viewport (SurfaceLowest inset card, 1px Outline, zero shadow).
		// It follows the terminal's own frames (Ghostty) or st.outRev (fallback)
		// only, so output never rebuilds the input bar below!
		ui.Box().Key("pty-viewport-pad").Style(
			style.Grow(1), style.MinHeight(0), style.Width(style.Fill),
			style.Padding(6, 10, 4, 10),
		).Children(func() {
			ui.Box().Key("pty-viewport-frame").Style(
				style.Width(style.Fill), style.Height(style.Fill), style.Radius(10),
				style.Background(theme.SurfaceLowest),
				style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.Overflow(style.Clip),
			).Children(func() {
				if term != nil {
					// The Ghostty terminal itself: it fits its grid to the view,
					// scrolls its own scrollback and takes the keyboard.
					ui.Column().Key("pty-term-"+activeKey).Style(
						style.Width(style.Fill), style.Height(style.Fill),
					).Children(func() {
						ui.Box().Key("pty-term-view").Style(
							style.Grow(1), style.MinHeight(0), style.Width(style.Fill),
						).Children(func() {
							terminal.View(term).Style(style.Width(style.Fill), style.Height(style.Fill))
						})
						ui.Dynamic(func() {
							_ = st.outRev.Get()
							if !sess.Running() {
								ui.Box().Key("pty-exited-pad").Style(
									style.Width(style.Fill), style.Padding(0, 8, 8, 8), style.NoShrink(true),
								).Children(func() {
									s.ptyExitedBanner(activeKey)
								})
							}
						})
					})
					return
				}

				// Fallback: the line buffer's lines, as text.
				sv := ui.ScrollView().Key("pty-viewport").Style(style.Width(style.Fill), style.Height(style.Fill))
				var inner ui.Element
				sv.Children(func() {
					inner = ui.Column().Key("pty-lines").Style(
						style.Width(style.Fill), style.Padding(8, 10), style.Gap(2),
					)
					inner.Children(func() {
						ui.Dynamic(func() {
							_ = st.outRev.Get()
							st.mu.Lock()
							curSess := st.sessions[activeKey]
							curErr := st.errForLocked(activeKey)
							st.mu.Unlock()

							// The lines as a reader wants them: without the markers
							// of the agent's commands (termhost.Session.Exec).
							var lines []string
							if curSess != nil {
								lines = curSess.ReadScreen(300)
							}
							if curErr != "" {
								ui.Text(s.tr("终端启动失败：", "PTY failed to start: ")+curErr).Style(
									style.Font(mono), style.FontSize(11.5), style.TextColor(theme.ErrFg),
								)
								return
							}
							if len(lines) == 0 {
								ui.Text(s.tr("$ 终端已就绪，输入命令并按回车执行…", "$ Shell ready — type a command and press Enter…")).Style(
									style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3),
								)
							} else {
								for i, ln := range lines {
									display := ln
									if display == "" {
										display = " "
									}
									ui.Text(display).Key(fmt.Sprintf("pty-ln-%d", i)).Style(
										style.Font(mono), style.FontSize(11.5), style.LineHeight(1.42),
										style.TextColor(theme.Ink),
									)
								}
							}
							if curSess != nil && !curSess.Running() {
								s.ptyExitedBanner(activeKey)
							}
						})
					})
				})
				svSz := sv.Size()
				inSz := inner.Size()
				ui.Effect(func() {
					sz := svSz.Get()
					sh := sz.Height
					sw := sz.Width
					if sw > 0 && sh > 0 {
						cols := max(40, int((sw-20)/7.0))
						rows := max(8, int((sh-16)/16.5))
						s.resizeSessionPTY(activeKey, cols, rows)
					}
					ih := inSz.Get().Height
					if sh > 0 && ih > sh {
						sv.ScrollTo(0, ih-sh)
					}
				})
			})
		})

		// Interactive command input bar at bottom (stable Key, never rebuilt on PTY output!)
		ui.Row().Key("pty-input-bar").Style(
			style.Height(36), style.Padding(0, 10, 6, 10), style.Gap(8),
			style.Align(style.Center), style.NoShrink(true),
		).Children(func() {
			var cmdIn *ui.TextInputElement
			ui.Row().Key("pty-cmd-wrap").Style(
				style.Grow(1), style.MinWidth(0), style.Height(28),
				style.Padding(0, 10), style.Gap(6), style.Align(style.Center),
				style.Radius(10), style.Background(theme.SurfaceLowest),
				style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Text("$").Style(
					style.Font(mono), style.FontSize(11.5), style.FontWeight(600),
					style.TextColor(accent.Primary), style.NoShrink(true),
				)
				cmdIn = s.bindInput("pty:cmd", &st.cmdDraft, nil)
				cmdIn.
					Placeholder(s.tr("输入 shell 命令并回车（空回车发送换行）…", "Type a shell command and press Enter…")).
					OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyEnter && k.Mods == 0 {
							raw := k.Text()
							st.setWantFocus(true)
							wbExt(s).wbWantFocus = false
							_ = s.sendPTYCommand(activeKey, raw)
							st.cmdDraft = ""
							cmdSig.Set("")
							k.SetText("")
							cmdIn.Focus()
							s.onMain(func() {
								if s.console.wbTermOpen && st.wantsFocus() {
									cmdIn.Focus()
								}
							})
							return true
						}
						return false
					}).
					Key("pty-cmd-in-"+activeKey).
					OnFocus(func(in bool) {
						if in {
							st.setWantFocus(true)
							wbExt(s).wbWantFocus = false
							s.console.wbCompFocused = false
						}
					}).
					Style(
						style.Grow(1), style.MinWidth(0),
						style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink),
						style.Background(style.Transparent), style.BorderWidth(0), style.Padding(0, 2),
					)
				if st.wantsFocus() {
					cmdIn.AutoFocus()
				}
			})
			ui.Row().Key("pty-run").Style(
				style.Height(28), style.Padding(0, 12), style.Radius(999),
				style.Align(style.Center), style.Background(accent.Primary),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("运行", "Run")).Children(func() {
				ui.Text(s.tr("运行", "Run")).Style(
					style.FontSize(11.5), style.FontWeight(500), style.TextColor(accent.OnPrimary),
				)
			}).OnClick(func() {
				st.setWantFocus(true)
				submitCmd()
				if cmdIn != nil {
					cmdIn.Focus()
				}
			})
		})
	})
}

// ptyExitedBanner tells that the tab's shell has exited, with the button
// that starts a new one: a shell that exits is never restarted by itself.
func (s *Shell) ptyExitedBanner(tabKey string) {
	accent := s.consoleAccent()
	ui.Row().Key("pty-exited-banner").Style(
		style.Margin(6, 0, 0, 0), style.Padding(6, 10), style.Radius(8), style.Gap(8),
		style.Align(style.Center), style.Background(theme.SurfaceLow),
	).Children(func() {
		ui.Text(s.tr("进程已结束（可点击重启打开新 Shell）", "Shell process exited")).Style(
			style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1),
		)
		ui.Box().Key("pty-exited-restart").Style(
			style.Padding(3, 10), style.Radius(999), style.Background(accent.Primary),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("重新启动终端", "Restart Shell")).Children(func() {
			ui.Text(s.tr("重启", "Restart")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnPrimary))
		}).OnClick(func() {
			_, _ = s.restartSessionPTY(tabKey, "")
		})
	})
}

// ptyFindBar is the compact find row over a Ghostty terminal: typing
// searches the screen and the scrollback (terminal.Terminal.Search), Enter
// and ↑ go to the match before (SearchNext, toward older output),
// Shift+Enter and ↓ to the one after (SearchPrevious), and Escape or ×
// ends the search (EndSearch). The count comes from the terminal's
// OnSearch, through st.findInfo.
func (s *Shell) ptyFindBar(tabKey string, term *terminal.Terminal) {
	st := ptyExt(s)
	closeFind := func() {
		s.closePTYFind(tabKey)
		s.invalidate()
	}
	ui.Row().Key("pty-find-bar").Style(
		style.Height(30), style.Padding(4, 10, 0, 10), style.Gap(6),
		style.Align(style.Center), style.NoShrink(true),
	).Children(func() {
		ui.Row().Key("pty-find-wrap").Style(
			style.Grow(1), style.MinWidth(0), style.Height(24),
			style.Padding(0, 8), style.Gap(6), style.Align(style.Center),
			style.Radius(8), style.Background(theme.SurfaceLowest),
			style.BorderWidth(1), style.BorderColor(theme.Outline),
		).Children(func() {
			in := s.bindInput("pty:find", &st.findDraft, func(text string) {
				// An empty text ends the search and its highlights.
				term.Search(text)
			})
			in.
				Placeholder(s.tr("在终端中查找…", "Find in terminal…")).
				OnTextKey(func(k ui.TextKey) bool {
					switch {
					case k.Key == ui.KeyEnter && k.Mods == 0:
						term.SearchNext()
						return true
					case k.Key == ui.KeyEnter && k.Mods == ui.Shift:
						term.SearchPrevious()
						return true
					case k.Key == ui.KeyEscape:
						closeFind()
						return true
					}
					return false
				}).
				Key("pty-find-in-"+tabKey).
				Style(
					style.Grow(1), style.MinWidth(0),
					style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink),
					style.Background(style.Transparent), style.BorderWidth(0), style.Padding(0, 2),
				)
			in.AutoFocus()
			ui.Dynamic(func() {
				if info := st.findInfo.Get(); info != "" {
					ui.Text(info).Key("pty-find-count").Style(
						style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3),
						style.SingleLine(true), style.NoShrink(true),
					)
				}
			})
		})
		findAct := func(key, glyph, label string, onClick func()) {
			ui.Box().Key(key).Style(
				style.Width(22), style.Height(22), style.Radius(999),
				style.Align(style.Center), style.Justify(style.Center),
				style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(label).Tooltip(label).Children(func() {
				ui.Text(glyph).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
			}).OnClick(onClick)
		}
		findAct("pty-find-prev", "↑", s.tr("上一个匹配", "Previous match"), term.SearchNext)
		findAct("pty-find-next", "↓", s.tr("下一个匹配", "Next match"), term.SearchPrevious)
		findAct("pty-find-close", "×", s.tr("关闭查找", "Close find"), closeFind)
	})
}

// ---- the shared terminal of the MCP tools ----

// ptyAgentTerminal runs the agent's terminal_exec and terminal_read in the
// drawer's own tabs, so the user watches the commands run and both type
// into one shell. Its methods run on MCP goroutines: they touch the
// drawer's state under its lock, and shell state on the main thread only.
type ptyAgentTerminal struct{ s *Shell }

var _ mcpserver.TerminalExecutor = ptyAgentTerminal{}

// TerminalExecutor returns the shared sidebar terminal for the MCP terminal
// tools: pass it to mcpserver.Server.RegisterTerminalTools.
func (s *Shell) TerminalExecutor() mcpserver.TerminalExecutor { return ptyAgentTerminal{s} }

// agentPTYTab returns the active terminal tab of a workbench session, and
// its session if it has one: the session the drawer showed last when
// sessionID is empty.
func (s *Shell) agentPTYTab(sessionID string) (id, tabKey string, sess *termhost.Session) {
	st := ptyExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	id = strings.TrimSpace(sessionID)
	if id == "" {
		id = st.lastSessID
	}
	id = normalizePTYSessID(id)
	_, tabKey = st.ensureTabsLocked(id)
	return id, tabKey, st.sessions[tabKey]
}

// agentPTYWorkDir asks the main thread where a session's terminal starts:
// "" when it cannot tell in time, which is the home directory.
func (s *Shell) agentPTYWorkDir(ctx context.Context, sessID string) string {
	got := make(chan string, 1)
	s.onMainNoInv(func() {
		if rec := s.sessionByID(sessID); rec != nil {
			if wd := strings.TrimSpace(s.wbEffectiveWorkDir(rec)); wd != "" {
				if fi, err := os.Stat(wd); err == nil && fi.IsDir() {
					got <- wd
					return
				}
			}
		}
		got <- s.defaultPTYWorkDir()
	})
	select {
	case dir := <-got:
		return dir
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}
	return ""
}

// revealPTYDrawer opens the terminal drawer on its live tab when the user
// is in the session the agent runs a command for, so the command is seen.
func (s *Shell) revealPTYDrawer(sessID string, spawned bool) {
	s.onMainNoInv(func() {
		if s.currentPTYSessID() != sessID {
			return
		}
		st := ptyExt(s)
		st.mu.Lock()
		changed := spawned || st.activeTab != ptyTabLive
		st.activeTab = ptyTabLive
		st.mu.Unlock()
		if !s.console.wbTermOpen {
			s.console.wbTermOpen = true
			changed = true
		}
		if changed {
			s.invalidate()
		}
	})
}

func (a ptyAgentTerminal) TerminalExec(ctx context.Context, req mcpserver.TerminalExecRequest) (mcpserver.TerminalExecResult, error) {
	s := a.s
	id, tabKey, sess := s.agentPTYTab(req.SessionID)
	spawned := false
	if sess == nil || !sess.Running() {
		// Running a command is as explicit as the Restart button: a tab
		// whose shell has exited gets a new one.
		dir := strings.TrimSpace(req.WorkDir)
		if fi, err := os.Stat(dir); dir == "" || err != nil || !fi.IsDir() {
			dir = s.agentPTYWorkDir(ctx, id)
		}
		var err error
		if sess, err = s.spawnSessionPTY(tabKey, dir); err != nil {
			return mcpserver.TerminalExecResult{ExitCode: -1}, err
		}
		spawned = true
	}
	s.revealPTYDrawer(id, spawned)
	res, err := sess.Exec(ctx, req.Command, req.Timeout)
	// The command may have changed the directory the header shows.
	ptyExt(s).scheduleOutRev(s)
	return mcpserver.TerminalExecResult{
		Output:    res.Output,
		ExitCode:  res.ExitCode,
		TimedOut:  res.TimedOut,
		Truncated: res.Truncated,
		Cwd:       res.Dir,
	}, err
}

func (a ptyAgentTerminal) TerminalRead(_ context.Context, req mcpserver.TerminalReadRequest) (mcpserver.TerminalScreen, error) {
	// Reading starts nothing: a tab without a terminal reads as empty.
	_, _, sess := a.s.agentPTYTab(req.SessionID)
	if sess == nil {
		return mcpserver.TerminalScreen{}, nil
	}
	return mcpserver.TerminalScreen{
		Text:    strings.Join(sess.ReadScreen(req.MaxLines), "\n"),
		Cwd:     sess.Dir(),
		Running: sess.Running(),
		Busy:    sess.Busy(),
	}, nil
}
