package shell

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/ptyterm"
	"agentlite/internal/theme"
)

const (
	ptyTabLive  = "pty"
	ptyTabTrace = "trace"
)

// ptyClearMark records a visual clear watermark for a session's PTY output so
// "清空" clears the viewport without sending control chars to foreground jobs.
type ptyClearMark struct {
	count  int
	anchor string
}

type ptyTabEntry struct {
	key string
	num int
}

type ptySizePair struct {
	cols int
	rows int
}

// ptyDrawerState holds per-*Shell interactive PTY terminal sessions and drawer
// UI state via a package-level map (merge-safe: zero edits to shell.go).
type ptyDrawerState struct {
	mu           sync.Mutex
	sessions     map[string]*ptyterm.Session
	clearMark    map[string]ptyClearMark
	lastErrs     map[string]string
	lastSize     map[string]ptySizePair
	tabs         map[string][]ptyTabEntry // workbench sessID -> ordered PTY tabs
	activeTabKey map[string]string        // workbench sessID -> active tab key
	tabSeq       map[string]int           // workbench sessID -> monotonic tab counter
	activeTab    string                   // "pty" | "trace"
	cmdDraft     string
	wantFocus    bool
	outRev       *ui.Signal[uint64]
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
		sessions:     map[string]*ptyterm.Session{},
		clearMark:    map[string]ptyClearMark{},
		lastErrs:     map[string]string{},
		lastSize:     map[string]ptySizePair{},
		tabs:         map[string][]ptyTabEntry{},
		activeTabKey: map[string]string{},
		tabSeq:       map[string]int{},
		activeTab:    ptyTabLive,
		outRev:       ui.NewSignal[uint64](0),
	}
	ptyExtMap[s] = st
	return st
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

// ensureSessionPTY returns an active interactive *ptyterm.Session for sessID,
// spawning one lazily in cwd if none is running yet. Output updates stream live
// to the UI via a coalesced OnUpdate -> st.bumpOutRev() hook so the command
// input never loses focus during output streaming.
func (s *Shell) ensureSessionPTY(sessID, cwd string) (*ptyterm.Session, error) {
	id := normalizePTYSessID(sessID)
	st := ptyExt(s)

	st.mu.Lock()
	if existing, ok := st.sessions[id]; ok && existing != nil {
		if existing.Running() {
			st.mu.Unlock()
			return existing, nil
		}
		delete(st.sessions, id)
		delete(st.clearMark, id)
		delete(st.lastSize, id)
		st.mu.Unlock()
		_ = existing.Close()
	} else {
		st.mu.Unlock()
	}

	workDir := strings.TrimSpace(cwd)
	if workDir == "" {
		workDir = s.defaultPTYWorkDir()
	}

	ptySess, err := ptyterm.New(workDir, nil, 100, 28)
	if err != nil {
		st.mu.Lock()
		st.setErrLocked(id, err.Error())
		st.mu.Unlock()
		st.bumpOutRev()
		return nil, err
	}

	var invPending atomic.Bool
	ptySess.OnUpdate(func() {
		if invPending.CompareAndSwap(false, true) {
			s.onMain(func() {
				invPending.Store(false)
				st.bumpOutRev()
			})
		}
	})

	st.mu.Lock()
	// Guard against a concurrent caller spawning a session for the same ID.
	if existing, ok := st.sessions[id]; ok && existing != nil && existing.Running() {
		st.mu.Unlock()
		_ = ptySess.Close()
		return existing, nil
	}
	st.sessions[id] = ptySess
	delete(st.clearMark, id)
	delete(st.lastSize, id)
	st.setErrLocked(id, "")
	st.mu.Unlock()
	st.bumpOutRev()
	return ptySess, nil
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
	}
	if !cur.Running() {
		msg := s.tr("终端会话已结束，请点击「重启」开启新 Shell", "Terminal session exited — click Restart")
		st.mu.Lock()
		st.setErrLocked(id, "")
		st.mu.Unlock()
		s.wbNotify(msg)
		st.bumpOutRev()
		return ptyterm.ErrClosed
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
	delete(st.sessions, id)
	delete(st.clearMark, id)
	delete(st.lastErrs, id)
	delete(st.lastSize, id)
	st.mu.Unlock()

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
	list := make([]*ptyterm.Session, 0, len(st.sessions))
	for id, sess := range st.sessions {
		if sess != nil {
			list = append(list, sess)
		}
		delete(st.sessions, id)
	}
	clear(st.clearMark)
	clear(st.lastErrs)
	clear(st.lastSize)
	clear(st.tabs)
	clear(st.activeTabKey)
	clear(st.tabSeq)
	st.mu.Unlock()

	for _, sess := range list {
		_ = sess.Close()
	}
}

// CloseAllPTYSessions is the exported shutdown hook for closing all PTY sessions.
func (s *Shell) CloseAllPTYSessions() {
	s.closeAllPTYSessions()
}

func (s *Shell) restartSessionPTY(sessID, cwd string) (*ptyterm.Session, error) {
	id := normalizePTYSessID(sessID)
	st := ptyExt(s)
	if strings.TrimSpace(cwd) == "" {
		st.mu.Lock()
		if cur := st.sessions[id]; cur != nil {
			cwd = cur.Cwd()
		}
		st.mu.Unlock()
	}
	s.closeSessionPTY(id)
	sess, err := s.ensureSessionPTY(id, cwd)
	st.bumpOutRev()
	s.invalidate()
	return sess, err
}

func (s *Shell) clearPTYOutput(sessID string) {
	id := normalizePTYSessID(sessID)
	st := ptyExt(s)
	st.mu.Lock()
	sess := st.sessions[id]
	st.mu.Unlock()
	if sess == nil {
		return
	}
	all := sess.SnapshotLines(0)
	mark := ptyClearMark{count: len(all)}
	if len(all) > 0 {
		mark.anchor = all[len(all)-1]
	}
	st.mu.Lock()
	st.clearMark[id] = mark
	st.mu.Unlock()
	st.bumpOutRev()
}

func (s *Shell) visiblePTYLines(sessID string, sess *ptyterm.Session, maxLines int) []string {
	if sess == nil {
		return nil
	}
	id := normalizePTYSessID(sessID)
	st := ptyExt(s)
	st.mu.Lock()
	mark, hasMark := st.clearMark[id]
	st.mu.Unlock()

	if !hasMark || mark.count == 0 {
		return sess.SnapshotLines(maxLines)
	}
	all := sess.SnapshotLines(0)
	start := 0
	if mark.count <= len(all) && (mark.anchor == "" || all[mark.count-1] == mark.anchor) {
		start = mark.count
	} else if mark.anchor != "" {
		// Ring buffer wrapped past DefaultMaxLines; locate anchor from the tail.
		for i := len(all) - 1; i >= 0; i-- {
			if all[i] == mark.anchor {
				start = i + 1
				break
			}
		}
	}
	if start >= len(all) {
		return nil
	}
	lines := all[start:]
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines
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
//   - "交互终端" (Live PTY): real interactive shell viewport + multi-tab + command bar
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
	st.mu.Unlock()

	// Only auto-spawn on first open when sess == nil! Once a shell exits
	// (sess != nil && !sess.Running()), stay in Exited state until user clicks Restart.
	if activeTab == ptyTabLive && sess == nil && lastErr == "" {
		if spawned, err := s.ensureSessionPTY(activeKey, ""); err == nil {
			sess = spawned
		}
	}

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

		// Live PTY output viewport (SurfaceLowest inset card, 1px Outline, zero shadow)
		// Subscribes ONLY to st.outRev so output updates never rebuild the input bar below!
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

							lines := s.visiblePTYLines(activeKey, curSess, 300)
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
										_, _ = s.restartSessionPTY(activeKey, "")
									})
								})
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
