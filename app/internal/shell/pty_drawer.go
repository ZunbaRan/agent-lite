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

// ptyDrawerState holds per-*Shell interactive PTY terminal sessions and drawer
// UI state via a package-level map (merge-safe: zero edits to shell.go).
type ptyDrawerState struct {
	mu        sync.Mutex
	sessions  map[string]*ptyterm.Session
	clearMark map[string]ptyClearMark
	activeTab string // "pty" | "trace"
	cmdDraft  string
	lastErr   string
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
		sessions:  map[string]*ptyterm.Session{},
		clearMark: map[string]ptyClearMark{},
		activeTab: ptyTabLive,
	}
	ptyExtMap[s] = st
	return st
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
	if s.mem != nil {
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
// to the UI via a coalesced OnUpdate -> s.onMain(s.invalidate) hook.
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
		st.lastErr = err.Error()
		st.mu.Unlock()
		return nil, err
	}

	var invPending atomic.Bool
	ptySess.OnUpdate(func() {
		if invPending.CompareAndSwap(false, true) {
			s.onMain(func() {
				invPending.Store(false)
				s.invalidate()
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
	st.lastErr = ""
	st.mu.Unlock()
	return ptySess, nil
}

// closeSessionPTY terminates and removes the PTY session associated with sessID.
func (s *Shell) closeSessionPTY(sessID string) {
	id := normalizePTYSessID(sessID)
	st := ptyExt(s)

	st.mu.Lock()
	sess := st.sessions[id]
	delete(st.sessions, id)
	delete(st.clearMark, id)
	st.mu.Unlock()

	if sess != nil {
		_ = sess.Close()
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
	s.invalidate()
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
//   - "交互终端" (Live PTY): real interactive shell viewport + command bar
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
	sess := st.sessions[sessID]
	lastErr := st.lastErr
	st.mu.Unlock()

	if activeTab == ptyTabLive && (sess == nil || !sess.Running()) && lastErr == "" {
		if spawned, err := s.ensureSessionPTY(sessID, ""); err == nil {
			sess = spawned
		} else {
			lastErr = err.Error()
		}
	}

	cwdLabel := shortenPTYPath(s.defaultPTYWorkDir())
	running := false
	if sess != nil {
		if c := shortenPTYPath(sess.Cwd()); c != "" {
			cwdLabel = c
		}
		running = sess.Running()
	}

	submitCmd := func() {
		raw := strings.TrimRight(st.cmdDraft, "\r\n")
		if strings.TrimSpace(raw) == "" {
			return
		}
		cur, err := s.ensureSessionPTY(sessID, "")
		if err != nil {
			s.invalidate()
			return
		}
		if err := cur.SendLine(raw); err != nil {
			st.mu.Lock()
			st.lastErr = err.Error()
			st.mu.Unlock()
		}
		s.setStr("pty:cmd", &st.cmdDraft, "")
		s.invalidate()
	}

	ui.Column().Key("c-pty-drawer").Style(
		style.Height(height), style.Width(style.Fill),
		style.Background(theme.SurfaceLow), style.NoShrink(true),
	).Children(func() {
		// 1px top border
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		// 32px header strip
		ui.Row().Key("c-pty-header").Style(
			style.Height(32), style.Padding(0, 12), style.Gap(8),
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

			// Live Cwd mono label
			if cwdLabel != "" {
				ui.Text(cwdLabel).Key("pty-cwd").Style(
					style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3),
					style.SingleLine(true), style.Grow(1), style.MinWidth(0),
				)
			} else {
				ui.Spacer()
			}

			if activeTab == ptyTabLive {
				// Running / Exited subtle pill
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
					if sess != nil {
						_ = sess.Interrupt()
					}
				})
				headerAct("pty-clear", s.tr("清空", "Clear"), func() {
					s.clearPTYOutput(sessID)
				})
				headerAct("pty-restart", s.tr("重启", "Restart"), func() {
					_, _ = s.restartSessionPTY(sessID, "")
				})
			} else {
				ui.Box().Key("pty-clear").Style(
					style.Padding(2, 8), style.Radius(999),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("清空", "Clear")).Children(func() {
					ui.Text(s.tr("清空", "Clear")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2))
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
		lines := s.visiblePTYLines(sessID, sess, 300)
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
						if lastErr != "" {
							ui.Text(s.tr("终端启动失败：", "PTY failed to start: ")+lastErr).Style(
								style.Font(mono), style.FontSize(11.5), style.TextColor(theme.ErrFg),
							)
							return
						}
						if len(lines) == 0 {
							ui.Text(s.tr("$ 终端已就绪，输入命令并按回车执行…", "$ Shell ready — type a command and press Enter…")).Style(
								style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3),
							)
							return
						}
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
					})
				})
				svSz := sv.Size()
				inSz := inner.Size()
				ui.Effect(func() {
					sh := svSz.Get().Height
					ih := inSz.Get().Height
					if sh > 0 && ih > sh {
						sv.ScrollTo(0, ih-sh)
					}
				})
			})
		})

		// Interactive command input bar at bottom
		ui.Row().Key("pty-input-bar").Style(
			style.Height(36), style.Padding(0, 10, 6, 10), style.Gap(8),
			style.Align(style.Center), style.NoShrink(true),
		).Children(func() {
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
				s.bindInput("pty:cmd", &st.cmdDraft, nil).
					Placeholder(s.tr("输入 shell 命令并回车…", "Type a shell command and press Enter…")).
					OnSubmit(submitCmd).
					Key("pty-cmd-in").
					Style(
						style.Grow(1), style.MinWidth(0),
						style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink),
						style.Background(style.Transparent), style.BorderWidth(0), style.Padding(0, 2),
					)
			})
			ui.Row().Key("pty-run").Style(
				style.Height(28), style.Padding(0, 12), style.Radius(999),
				style.Align(style.Center), style.Background(accent.Primary),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("运行", "Run")).Children(func() {
				ui.Text(s.tr("运行", "Run")).Style(
					style.FontSize(11.5), style.FontWeight(500), style.TextColor(accent.OnPrimary),
				)
			}).OnClick(submitCmd)
		})
	})
}
