// Package termhost hosts the terminals of the Workbench drawer, one per tab.
//
// A tab is a Ghostty terminal (github.com/egoist/mygo/plugins/terminal, drawn
// by terminal.View) when libghostty-vt loads, and an internal/ptyterm line
// buffer when it does not, as on headless test machines. Both run the user's
// shell in a pseudo-terminal and take the same calls, so the drawer, the MCP
// tools and the tests need not know which one they talk to.
//
// Exec runs a command in a tab's shell, visibly, and returns its output and
// exit code: the user and the agent share one terminal.
package termhost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/ptyterm"
)

// Mode is what backs a session.
type Mode int

const (
	// ModeFallback is the internal/ptyterm line buffer: plain lines, no
	// full-screen programs.
	ModeFallback Mode = iota
	// ModeGhostty is a terminal.Terminal, shown with terminal.View.
	ModeGhostty
)

func (m Mode) String() string {
	if m == ModeGhostty {
		return "ghostty"
	}
	return "fallback"
}

const (
	// DefaultExecTimeout is Exec's timeout when none is given.
	DefaultExecTimeout = 120 * time.Second
	// execStartGrace is how long Exec waits for the shell to start the
	// command before it reports the foreground as busy.
	execStartGrace = 15 * time.Second
	// interruptGrace is how long an interrupted Exec waits for its end
	// marker before it gives the tab back.
	interruptGrace = 1500 * time.Millisecond

	defaultCols = 100
	defaultRows = 28
	// maxOrphanLines bounds the output of an Exec whose start marker left
	// the scrollback.
	maxOrphanLines = 2000

	markerHead  = "__AL_"
	markerBegin = "BEGIN_"
	markerEnd   = "END_"
)

var (
	// ErrBusy is returned by Exec when the tab already runs an Exec command,
	// or when its foreground is taken by another program.
	ErrBusy = errors.New("termhost: terminal tab is busy")
	// ErrClosed is returned when the tab's shell has exited or was closed.
	ErrClosed = ptyterm.ErrClosed
	// ErrNoSession is returned for a tab without a session.
	ErrNoSession = errors.New("termhost: no terminal session for this tab")
	// ErrInterrupted is returned by an Exec that was interrupted and whose
	// command did not report an exit code.
	ErrInterrupted = errors.New("termhost: command interrupted")
)

// Options configure a Host.
type Options struct {
	// Env adds to the environment of every shell, as "KEY=value".
	Env []string
	// ForceFallback skips Ghostty even when libghostty-vt is available, for
	// tests and headless runs, where nothing draws a terminal.View.
	// AGENT_LITE_TERM_FALLBACK=1 in the environment does the same.
	ForceFallback bool
	// Theme and DarkTheme are the terminal's colors: LightTheme and
	// DarkTheme when nil.
	Theme, DarkTheme *terminal.Theme
	// FontSize is the size of the terminal's text in DIPs: 12 when zero.
	FontSize float32
	// Cols and Rows size a fallback session until it is resized: 100×28
	// when zero. A Ghostty session takes the size of its view.
	Cols, Rows int
	// OnUpdate is told that a tab has something new to show outside the
	// terminal view itself: fallback output, a new title, a possible change
	// of directory, an exit. It runs on a goroutine of the session.
	OnUpdate func(tabKey string)
	// OnTitle and OnExit run on a goroutine of the session. A fallback
	// session has no title, and its exit code is -1.
	OnTitle func(tabKey, title string)
	OnExit  func(tabKey string, code int)
	// OpenLink takes what a Command+click opens in a Ghostty session, on
	// the main thread (see terminal.Options.OpenLink).
	OpenLink func(link string) bool
	// OnSearch runs on the main thread as the status of a Ghostty
	// session's search changes (see terminal.Options.OnSearch), for a find
	// bar's "1 of 3".
	OnSearch func(tabKey string, status terminal.SearchStatus)
}

var ghostty struct {
	once sync.Once
	err  error
}

// GhosttyAvailable loads libghostty-vt, once, and returns why it is not
// available, or nil.
func GhosttyAvailable() error {
	ghostty.once.Do(func() { ghostty.err = terminal.Load() })
	return ghostty.err
}

// LightTheme returns the terminal's colors on Agent Lite's light surfaces.
func LightTheme() *terminal.Theme {
	t := terminal.LightTheme()
	t.Foreground = style.Hex("#1A1C21")
	t.Background = style.Hex("#FFFFFF")
	t.Cursor = style.Hex("#335CBD")
	t.Selection = style.Hex("#335CBD").Alpha(0.22)
	return t
}

// DarkTheme returns the terminal's colors on Agent Lite's dark surfaces.
func DarkTheme() *terminal.Theme {
	t := terminal.DarkTheme()
	t.Foreground = style.Hex("#F2F3F7")
	t.Background = style.Hex("#15161B")
	t.Cursor = style.Hex("#9DB4F5")
	t.Selection = style.Hex("#9DB4F5").Alpha(0.28)
	return t
}

// Host keeps the sessions of the drawer's tabs. Its methods are safe from
// any goroutine.
type Host struct {
	opts Options

	mu       sync.Mutex
	sessions map[string]*Session
	dark     bool
	darkSet  bool
}

// New makes a host. Nothing is loaded or started until a tab is ensured.
func New(opts Options) *Host {
	if opts.Theme == nil {
		opts.Theme = LightTheme()
	}
	if opts.DarkTheme == nil {
		opts.DarkTheme = DarkTheme()
	}
	if opts.FontSize <= 0 {
		opts.FontSize = 12
	}
	if opts.Cols <= 0 {
		opts.Cols = defaultCols
	}
	if opts.Rows <= 0 {
		opts.Rows = defaultRows
	}
	return &Host{opts: opts, sessions: map[string]*Session{}}
}

// Mode reports what new sessions are backed by. It loads libghostty-vt the
// first time, unless the host is forced to fall back.
func (h *Host) Mode() Mode {
	if h.opts.ForceFallback || os.Getenv("AGENT_LITE_TERM_FALLBACK") != "" {
		return ModeFallback
	}
	if GhosttyAvailable() != nil {
		return ModeFallback
	}
	return ModeGhostty
}

func normKey(tabKey string) string {
	if k := strings.TrimSpace(tabKey); k != "" {
		return k
	}
	return "main"
}

// Session returns the tab's session, running or exited, or nil.
func (h *Host) Session(tabKey string) *Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[normKey(tabKey)]
}

// Ensure returns the tab's running session, starting a shell in dir (the
// home directory when empty) when the tab has none or its shell has exited.
func (h *Host) Ensure(tabKey, dir string) (*Session, error) {
	key := normKey(tabKey)
	h.mu.Lock()
	old := h.sessions[key]
	if old != nil && old.Running() {
		h.mu.Unlock()
		return old, nil
	}
	delete(h.sessions, key)
	h.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}

	s, err := h.spawn(key, dir)
	if err != nil {
		return nil, err
	}

	h.mu.Lock()
	if cur := h.sessions[key]; cur != nil && cur.Running() {
		// Someone else started the tab meanwhile.
		h.mu.Unlock()
		_ = s.Close()
		return cur, nil
	}
	h.sessions[key] = s
	h.mu.Unlock()
	return s, nil
}

// Restart closes the tab's session and starts a new shell, in dir or, when
// dir is empty, where the old shell was.
func (h *Host) Restart(tabKey, dir string) (*Session, error) {
	key := normKey(tabKey)
	if strings.TrimSpace(dir) == "" {
		if old := h.Session(key); old != nil {
			dir = old.Dir()
		}
	}
	h.Close(key)
	return h.Ensure(key, dir)
}

func (h *Host) spawn(key, dir string) (*Session, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		dir, _ = os.UserHomeDir()
	}
	s := &Session{key: key, host: h, dir: dir, shell: shellKind()}
	var ghosttyErr error
	if h.Mode() == ModeGhostty {
		h.mu.Lock()
		light, dark := h.opts.Theme, h.opts.DarkTheme
		if h.darkSet {
			if h.dark {
				light = dark
			} else {
				dark = light
			}
		}
		h.mu.Unlock()
		term, err := terminal.New(terminal.Options{
			Dir:              dir,
			Env:              append([]string(nil), h.opts.Env...),
			ShellIntegration: true,
			Font:             terminal.Font{Size: h.opts.FontSize},
			Theme:            light,
			DarkTheme:        dark,
			OpenLink:         h.opts.OpenLink,
			OnSearch: func(status terminal.SearchStatus) {
				if h.opts.OnSearch != nil {
					h.opts.OnSearch(key, status)
				}
			},
			OnTitle: func(title string) {
				if h.opts.OnTitle != nil {
					h.opts.OnTitle(key, title)
				}
				h.notify(key)
			},
			OnExit: func(code int) { s.exited(code) },
			OnKey: func(mods ui.Modifiers, k ui.Key) bool {
				switch {
				case k == ui.KeyEnter:
					// The command may change the directory, which the
					// terminal reports without a callback.
					time.AfterFunc(350*time.Millisecond, func() { h.notify(key) })
				case mods == ui.Ctrl && k == ui.KeyC:
					s.interrupted()
				}
				return false
			},
		})
		if err == nil {
			s.term = term
			return s, nil
		}
		ghosttyErr = err
	}
	p, err := ptyterm.New(dir, append([]string(nil), h.opts.Env...), h.opts.Cols, h.opts.Rows)
	if err != nil {
		if ghosttyErr != nil {
			return nil, fmt.Errorf("%w (ghostty: %v)", err, ghosttyErr)
		}
		return nil, err
	}
	s.pty = p
	p.OnUpdate(func() {
		if !p.Running() {
			s.exited(-1)
			return
		}
		h.notify(key)
	})
	return s, nil
}

func (h *Host) notify(key string) {
	if h.opts.OnUpdate != nil {
		h.opts.OnUpdate(key)
	}
}

// SetDark makes every Ghostty session, and those started later, use the
// dark or the light theme, whatever the window's own appearance: Agent
// Lite's skin decides.
func (h *Host) SetDark(dark bool) {
	h.mu.Lock()
	if h.darkSet && h.dark == dark {
		h.mu.Unlock()
		return
	}
	h.dark, h.darkSet = dark, true
	th := h.opts.Theme
	if dark {
		th = h.opts.DarkTheme
	}
	list := make([]*Session, 0, len(h.sessions))
	for _, s := range h.sessions {
		list = append(list, s)
	}
	h.mu.Unlock()
	for _, s := range list {
		if s.term != nil && !s.closed.Load() {
			s.term.SetTheme(th, th)
		}
	}
}

func (h *Host) session(tabKey string) (*Session, error) {
	if s := h.Session(tabKey); s != nil {
		return s, nil
	}
	return nil, ErrNoSession
}

// Exec runs command in the tab's shell and returns its output and exit
// code; see Session.Exec. A tab without a running shell gets one, in the
// home directory.
func (h *Host) Exec(ctx context.Context, tabKey, command string, timeout time.Duration) (ExecResult, error) {
	s, err := h.Ensure(tabKey, "")
	if err != nil {
		return ExecResult{ExitCode: -1}, err
	}
	return s.Exec(ctx, command, timeout)
}

// ReadScreen returns the last maxLines lines the tab shows (all of them when
// maxLines is zero or less), without Exec's markers.
func (h *Host) ReadScreen(tabKey string, maxLines int) ([]string, error) {
	s, err := h.session(tabKey)
	if err != nil {
		return nil, err
	}
	return s.ReadScreen(maxLines), nil
}

// SendInput sends raw to the tab's program as if typed.
func (h *Host) SendInput(tabKey, raw string) error {
	s, err := h.session(tabKey)
	if err != nil {
		return err
	}
	return s.Write([]byte(raw))
}

// Interrupt sends Ctrl+C to the tab.
func (h *Host) Interrupt(tabKey string) error {
	s, err := h.session(tabKey)
	if err != nil {
		return err
	}
	return s.Interrupt()
}

// Clear clears what the tab shows; see Session.Clear.
func (h *Host) Clear(tabKey string) error {
	s, err := h.session(tabKey)
	if err != nil {
		return err
	}
	s.Clear()
	return nil
}

// Dir returns the tab's working directory, or "".
func (h *Host) Dir(tabKey string) string {
	if s := h.Session(tabKey); s != nil {
		return s.Dir()
	}
	return ""
}

// Running reports whether the tab's shell runs.
func (h *Host) Running(tabKey string) bool {
	s := h.Session(tabKey)
	return s != nil && s.Running()
}

// Close closes the tab's session and forgets it.
func (h *Host) Close(tabKey string) {
	key := normKey(tabKey)
	h.mu.Lock()
	s := h.sessions[key]
	delete(h.sessions, key)
	h.mu.Unlock()
	if s != nil {
		_ = s.Close()
	}
}

// CloseAll closes every session. The host can be used again.
func (h *Host) CloseAll() {
	h.mu.Lock()
	list := make([]*Session, 0, len(h.sessions))
	for k, s := range h.sessions {
		list = append(list, s)
		delete(h.sessions, k)
	}
	h.mu.Unlock()
	for _, s := range list {
		_ = s.Close()
	}
}

// ExecResult is the outcome of Exec.
type ExecResult struct {
	// Output is what the command printed, without the markers.
	Output string
	// ExitCode is the command's exit code: -1 when it is not known, as
	// when the command timed out.
	ExitCode int
	// TimedOut tells that the command still ran when the timeout passed.
	// It is left running: the tab stays busy until it ends or is
	// interrupted.
	TimedOut bool
	// Truncated tells that the start of the output left the scrollback.
	Truncated bool
	// Dir is the shell's working directory after the command.
	Dir string
}

// Session is one tab's terminal. Its methods are safe from any goroutine.
type Session struct {
	key   string
	host  *Host
	dir   string
	shell string

	// Exactly one of term and pty is set, for good.
	term *terminal.Terminal
	pty  *ptyterm.Session

	closed   atomic.Bool
	exitOnce sync.Once
	exitCode atomic.Int64

	mu    sync.Mutex
	exec  *execState
	clear clearMark
}

// execState is an Exec command the shell has not finished yet.
type execState struct {
	id   string
	done chan struct{} // closed once the tab is given back
	once sync.Once
}

// clearMark is where a fallback session's visible lines start after Clear:
// after the line that was last then, which prev preceded.
type clearMark struct {
	set        bool
	count      int
	prev, last string
}

// Key returns the session's tab key.
func (s *Session) Key() string { return s.key }

// Mode reports what backs the session.
func (s *Session) Mode() Mode {
	if s.term != nil {
		return ModeGhostty
	}
	return ModeFallback
}

// Terminal returns the Ghostty terminal to show with terminal.View, or nil
// for a fallback session.
func (s *Session) Terminal() *terminal.Terminal { return s.term }

// Running reports whether the shell runs.
func (s *Session) Running() bool {
	if s.closed.Load() {
		return false
	}
	if s.term != nil {
		select {
		case <-s.term.Done():
			return false
		default:
			return true
		}
	}
	return s.pty.Running()
}

// ExitCode returns the shell's exit code once it exited: -1 when unknown.
func (s *Session) ExitCode() int { return int(s.exitCode.Load()) }

// Dir returns the shell's working directory as it last reported it (OSC 7),
// or the one it started in.
func (s *Session) Dir() string {
	if s.term != nil {
		if d := s.term.Dir(); d != "" {
			return d
		}
		return s.dir
	}
	if d := s.pty.Cwd(); d != "" {
		return d
	}
	return s.dir
}

// Cwd is Dir, as ptyterm names it.
func (s *Session) Cwd() string { return s.Dir() }

// Title returns the title the program set, or "".
func (s *Session) Title() string {
	if s.term != nil {
		return s.term.Title()
	}
	return ""
}

// Busy reports whether an Exec command has the tab.
func (s *Session) Busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exec != nil
}

// Write sends data to the program as if typed.
func (s *Session) Write(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if !s.Running() {
		return ErrClosed
	}
	if s.term != nil {
		s.term.Send(data)
		return nil
	}
	return s.pty.Write(data)
}

// SendLine types a line and Enter.
func (s *Session) SendLine(line string) error {
	return s.Write([]byte(strings.TrimRight(line, "\r\n") + "\r"))
}

// Interrupt sends Ctrl+C. An Exec command that does not end with it gives
// the tab back a moment later.
func (s *Session) Interrupt() error {
	err := s.Write([]byte{0x03})
	s.interrupted()
	return err
}

// interrupted gives the tab back from an Exec command that Ctrl+C did not
// end with an exit code, as a full-screen program that took the key.
func (s *Session) interrupted() {
	s.mu.Lock()
	st := s.exec
	s.mu.Unlock()
	if st == nil {
		return
	}
	time.AfterFunc(interruptGrace, func() { s.release(st) })
}

// Resize sets the size of a fallback session's pseudo-terminal. A Ghostty
// session takes the size of its view.
func (s *Session) Resize(cols, rows int) error {
	if s.term != nil {
		return nil
	}
	return s.pty.Resize(cols, rows)
}

// Clear clears what the session shows: a Ghostty terminal's scrollback and
// screen above the prompt (terminal.Terminal.ClearScreen, which leaves a
// full-screen program alone and then reports false), or a fallback
// session's lines so far, without sending the program anything.
func (s *Session) Clear() bool {
	if s.term != nil {
		return s.term.ClearScreen()
	}
	all := s.pty.SnapshotLines(0)
	m := clearMark{set: true, count: len(all)}
	if n := len(all); n > 0 {
		m.last = all[n-1]
		if n > 1 {
			m.prev = all[n-2]
		}
	}
	s.mu.Lock()
	s.clear = m
	s.mu.Unlock()
	return true
}

// SnapshotLines returns the last maxLines lines of the screen and the
// scrollback, all of them when maxLines is zero or less, Clear or not.
func (s *Session) SnapshotLines(maxLines int) []string {
	return tail(s.rawLines(), maxLines)
}

// VisibleLines is SnapshotLines of what a fallback session printed since
// Clear.
func (s *Session) VisibleLines(maxLines int) []string {
	lines := s.rawLines()
	if s.term == nil {
		s.mu.Lock()
		m := s.clear
		s.mu.Unlock()
		lines = afterClear(lines, m)
	}
	return tail(lines, maxLines)
}

// ReadScreen is VisibleLines without Exec's markers, and with the line Exec
// typed shown as the command it ran.
func (s *Session) ReadScreen(maxLines int) []string {
	return tail(stripMarkers(s.VisibleLines(0)), maxLines)
}

func (s *Session) rawLines() []string {
	if s.term == nil {
		return s.pty.SnapshotLines(0)
	}
	text := s.term.Text()
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	for i, ln := range lines {
		lines[i] = strings.TrimRight(ln, " \r")
	}
	// The rows under the cursor are empty.
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// Close hangs up the shell and frees the terminal.
func (s *Session) Close() error {
	if s.closed.Swap(true) {
		return nil
	}
	s.mu.Lock()
	st := s.exec
	s.mu.Unlock()
	if st != nil {
		s.release(st)
	}
	if s.term != nil {
		return s.term.Close()
	}
	return s.pty.Close()
}

// exited runs once when the shell ends.
func (s *Session) exited(code int) {
	s.exitOnce.Do(func() {
		s.exitCode.Store(int64(code))
		s.mu.Lock()
		st := s.exec
		s.mu.Unlock()
		if st != nil {
			s.release(st)
		}
		if s.closed.Load() {
			return
		}
		if s.host.opts.OnExit != nil {
			s.host.opts.OnExit(s.key, code)
		}
		s.host.notify(s.key)
	})
}

// release gives the tab back from st.
func (s *Session) release(st *execState) {
	s.mu.Lock()
	if s.exec == st {
		s.exec = nil
	}
	s.mu.Unlock()
	st.once.Do(func() { close(st.done) })
}

// Exec types command into the shell, where the user sees it run, and waits
// for it to end: it returns what the command printed and its exit code.
//
// The command is wrapped between two random markers the shell prints, the
// second with the exit code, which are taken out of the output. Exec
// refuses with ErrBusy while another Exec command has the tab, and when the
// shell does not start the command, as when a program in the foreground
// takes what is typed. After timeout (DefaultExecTimeout when zero or less)
// it returns what was printed so far with TimedOut set; the command is left
// running, and the tab stays busy until it ends or is interrupted.
func (s *Session) Exec(ctx context.Context, command string, timeout time.Duration) (ExecResult, error) {
	res := ExecResult{ExitCode: -1}
	if strings.TrimSpace(command) == "" {
		return res, errors.New("termhost: empty command")
	}
	if strings.ContainsRune(command, 0) {
		return res, errors.New("termhost: command contains a NUL byte")
	}
	if timeout <= 0 {
		timeout = DefaultExecTimeout
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !s.Running() {
		return res, ErrClosed
	}

	st := &execState{id: newMarkerID(), done: make(chan struct{})}
	s.mu.Lock()
	if cur := s.exec; cur != nil {
		s.mu.Unlock()
		// The command before may have ended since anyone looked.
		if _, _, _, finished, _ := parseExec(s.rawLines(), cur.id); !finished {
			return res, fmt.Errorf("%w: a previous command is still running; read the terminal, wait, or interrupt it first", ErrBusy)
		}
		s.release(cur)
		s.mu.Lock()
		if s.exec != nil {
			s.mu.Unlock()
			return res, fmt.Errorf("%w: another command just started", ErrBusy)
		}
	}
	s.exec = st
	s.mu.Unlock()

	if err := s.Write([]byte(wrapCommand(s.shell, command, st.id) + "\r")); err != nil {
		s.release(st)
		return res, err
	}

	start := time.Now()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	// A command that has less time than the grace is judged at its deadline.
	var graceC <-chan time.Time
	if timeout > execStartGrace {
		grace := time.NewTimer(execStartGrace)
		defer grace.Stop()
		graceC = grace.C
	}
	wait := 25 * time.Millisecond
	poll := time.NewTimer(wait)
	defer poll.Stop()

	snapshot := func() (started, finished bool) {
		out, code, started, finished, truncated := parseExec(s.rawLines(), st.id)
		res.Output = strings.Join(out, "\n")
		res.Truncated = truncated
		res.Dir = s.Dir()
		if finished {
			res.ExitCode = code
		}
		return started, finished
	}

	for {
		select {
		case <-poll.C:
			if _, finished := snapshot(); finished {
				s.release(st)
				return res, nil
			}
			if !s.Running() {
				s.release(st)
				return res, fmt.Errorf("%w: the shell exited while the command ran", ErrClosed)
			}
			// Quick commands answer at once; long ones need no hurry.
			if time.Since(start) > 2*time.Second {
				wait = 200 * time.Millisecond
			} else if wait < 100*time.Millisecond {
				wait += 15 * time.Millisecond
			}
			poll.Reset(wait)
		case <-graceC:
			if started, finished := snapshot(); finished {
				s.release(st)
				return res, nil
			} else if !started {
				go s.watch(st)
				return res, notStarted(execStartGrace)
			}
		case <-deadline.C:
			started, finished := snapshot()
			if finished {
				s.release(st)
				return res, nil
			}
			go s.watch(st)
			if !started {
				return res, notStarted(timeout)
			}
			res.TimedOut = true
			return res, nil
		case <-ctx.Done():
			if _, finished := snapshot(); finished {
				s.release(st)
				return res, nil
			}
			go s.watch(st)
			return res, ctx.Err()
		case <-st.done:
			// Interrupted without an exit code, or the session closed.
			if _, finished := snapshot(); finished {
				return res, nil
			}
			if !s.Running() {
				return res, fmt.Errorf("%w: the shell exited while the command ran", ErrClosed)
			}
			return res, ErrInterrupted
		}
	}
}

// notStarted is Exec's error when the shell did not print the start marker.
func notStarted(after time.Duration) error {
	return fmt.Errorf("%w: the shell did not start the command within %s; a program in the foreground is probably taking the input. What was typed is still in its input: read the terminal, then interrupt", ErrBusy, after)
}

// watch keeps the tab busy for a command Exec stopped waiting for, until
// the command ends, is interrupted, or the session does.
func (s *Session) watch(st *execState) {
	t := time.NewTicker(400 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-st.done:
			return
		case <-t.C:
			if !s.Running() {
				s.release(st)
				return
			}
			if _, _, _, finished, _ := parseExec(s.rawLines(), st.id); finished {
				s.release(st)
				return
			}
		}
	}
}

func newMarkerID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b[:])
}

// shellKind names the shell sessions run, as the terminal and ptyterm
// choose it: PowerShell (else cmd) on Windows; $SHELL, else zsh on macOS.
func shellKind() string {
	if runtime.GOOS == "windows" {
		for _, name := range []string{"pwsh.exe", "powershell.exe"} {
			if _, err := exec.LookPath(name); err == nil {
				return strings.TrimSuffix(name, ".exe")
			}
		}
		return "cmd"
	}
	if sh := strings.TrimSpace(os.Getenv("SHELL")); sh != "" {
		return filepath.Base(sh)
	}
	if runtime.GOOS == "darwin" {
		return "zsh"
	}
	if _, err := os.Stat("/bin/zsh"); err == nil {
		return "zsh"
	}
	return "sh"
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func psScriptExpr(command string) string {
	norm := strings.ReplaceAll(strings.ReplaceAll(command, "\r\n", "\n"), "\r", "\n")
	parts := strings.Split(norm, "\n")
	for i, p := range parts {
		parts[i] = psQuote(p)
	}
	return strings.Join(parts, " + \"`n\" + ")
}

func psUnquoteExpr(expr string) string {
	parts := strings.Split(expr, " + \"`n\" + ")
	for i, p := range parts {
		if len(p) >= 2 && p[0] == '\'' && p[len(p)-1] == '\'' {
			p = strings.ReplaceAll(p[1:len(p)-1], "''", "'")
		}
		parts[i] = p
	}
	return strings.Join(parts, "\n")
}

// wrapCommand returns the line Exec types for command: it prints the start
// marker, runs the command in the shell itself (so cd and exports stay),
// and prints the end marker with the exit code.
//
// The markers are typed in two pieces that printf/Write-Host joins (or caret-
// escaped in cmd.exe), so the echo of the line never holds one. The INT trap
// (and try/finally in PowerShell) keeps the shell from dropping the end marker
// when Ctrl+C ends the command, printing 130. The line starts with a space on
// shells that keep space-prefixed lines out of history.
func wrapCommand(shell, command, id string) string {
	switch shell {
	case "pwsh", "powershell":
		begin := "Write-Host (" + psQuote(markerHead) + " + " + psQuote(markerBegin+id) + ")"
		end := "Write-Host (\"`n\" + " + psQuote(markerHead) + " + " + psQuote(markerEnd+id+":") + " + $__al_ec)"
		body := ". ([scriptblock]::Create(" + psScriptExpr(command) + " + \"`n`$__al_ok = `$?\")) | Out-Default"
		return " " + begin +
			"; $__al_ec = 130; $__al_ok = $true; $global:LASTEXITCODE = 0; try { " + body +
			"; if (-not $__al_ok) { $__al_ec = if ($LASTEXITCODE) { [int]$LASTEXITCODE } else { 1 } } else { $__al_ec = 0 }" +
			" } catch { [Console]::Error.WriteLine($_); $__al_ec = if ($LASTEXITCODE) { [int]$LASTEXITCODE } else { 1 } }" +
			" finally { " + end + " }"
	case "cmd":
		oneLine := strings.ReplaceAll(strings.ReplaceAll(command, "\r\n", "\n"), "\r", "\n")
		oneLine = strings.Join(strings.Split(oneLine, "\n"), " & ")
		return "echo " + markerHead + "^" + markerBegin + id + "& " + oneLine + " & echo.& call echo " + markerHead + "^^" + markerEnd + id + ":%^errorlevel%"
	}
	begin := "printf '%s%s\\n' " + shellQuote(markerHead) + " " + shellQuote(markerBegin+id)
	end := func(status string) string {
		return "printf '\\n%s%s:%s\\n' " + shellQuote(markerHead) + " " + shellQuote(markerEnd+id) + " " + status
	}
	run := "eval " + shellQuote(command)
	if shell == "fish" {
		return " " + begin + "; " + run + "; " + end("$status")
	}
	return " " + begin + "; trap : INT; " + run + "; " + end(`"$?"`) + "; trap - INT"
}

// parseExec finds the output of the Exec command id in lines: the lines
// between its markers. started tells that the start marker printed, or the
// end one; finished that the end marker did, with the exit code. truncated
// tells that the start marker is gone, as scrolled out or cleared, and out
// is then what precedes the end marker.
func parseExec(lines []string, id string) (out []string, code int, started, finished, truncated bool) {
	begin := markerHead + markerBegin + id
	endPrefix := markerHead + markerEnd + id + ":"
	code = -1
	si := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == begin {
			si = i
			break
		}
	}
	ei := -1
	for i := si + 1; i < len(lines); i++ {
		rest, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), endPrefix)
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(rest); err == nil {
			ei, code = i, n
			break
		}
	}
	switch {
	case si < 0 && ei < 0:
		return nil, -1, false, false, false
	case ei < 0:
		out = lines[si+1:]
	case si < 0:
		truncated = true
		out = lines[:ei]
		if len(out) > maxOrphanLines {
			out = out[len(out)-maxOrphanLines:]
		}
	default:
		out = lines[si+1 : ei]
	}
	out = append([]string(nil), out...)
	if ei >= 0 && len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		// The newline the end marker prints before itself.
		out = out[:len(out)-1]
	}
	return out, code, true, ei >= 0, truncated
}

var (
	markerLineRe = regexp.MustCompile(`^` + markerHead + `(?:` + markerBegin + `|` + markerEnd + `)[0-9a-f]+(?::-?\d+)?$`)
	// wrapEchoRe matches the echo of a line wrapCommand made, on one line.
	wrapEchoRe = regexp.MustCompile(`^(.*?) ?printf '%s%s\\n' '` + markerHead + `' '` + markerBegin + `[0-9a-f]+'; (?:trap : INT; )?eval '(.*)'; printf '\\n%s%s:%s\\n' '` + markerHead + `' '` + markerEnd + `[0-9a-f]+' (?:"\$\?"|\$status)(?:; trap - INT)?$`)
	// wrapScrolledEchoRe matches a narrow-column readline echo where \r scrolled
	// off the leading BEGIN marker portion of wrapCommand.
	wrapScrolledEchoRe = regexp.MustCompile(`^.*eval '(.*)'; printf '\\n%s%s:%s\\n' '` + markerHead + `' '` + markerEnd + `[0-9a-f]+'.*$`)
	// wrapPSEchoRe matches a PowerShell echoed wrapper line.
	wrapPSEchoRe = regexp.MustCompile(`^(.*?) ?Write-Host \('` + markerHead + `' \+ '` + markerBegin + `[0-9a-f]+'\); \$__al_ec = 130; .*?\. \(\[scriptblock\]::Create\((.*?) \+ "` + "`" + `n` + "`" + `\$__al_ok = ` + "`" + `\$\?"\)\) \| Out-Default; .*finally \{ Write-Host \("` + "`" + `n" \+ '` + markerHead + `' \+ '` + markerEnd + `[0-9a-f]+:' \+ \$__al_ec\) \}$`)
	// wrapCmdEchoRe matches a cmd.exe echoed wrapper line.
	wrapCmdEchoRe = regexp.MustCompile(`^(.*?)echo ` + markerHead + `\^` + markerBegin + `[0-9a-f]+& (.*) & echo\.& call echo ` + markerHead + `\^\^` + markerEnd + `[0-9a-f]+:%\^errorlevel%$`)
)

// stripMarkers takes Exec's marker lines out of lines, and shows the lines
// it typed as the commands they ran.
func stripMarkers(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if markerLineRe.MatchString(t) {
			// The end marker follows an empty line of its own.
			if strings.HasPrefix(t, markerHead+markerEnd) && len(out) > 0 && out[len(out)-1] == "" {
				out = out[:len(out)-1]
			}
			continue
		}
		if m := wrapEchoRe.FindStringSubmatch(ln); m != nil {
			ln = strings.ReplaceAll(m[2], `'\''`, "'")
			if prompt := strings.TrimRight(m[1], " "); prompt != "" {
				ln = prompt + " " + ln
			}
		} else if m := wrapScrolledEchoRe.FindStringSubmatch(ln); m != nil {
			ln = strings.ReplaceAll(m[1], `'\''`, "'")
		} else if m := wrapPSEchoRe.FindStringSubmatch(ln); m != nil {
			cmd := psUnquoteExpr(m[2])
			if prompt := strings.TrimRight(m[1], " "); prompt != "" {
				ln = prompt + " " + cmd
			} else {
				ln = cmd
			}
		} else if m := wrapCmdEchoRe.FindStringSubmatch(ln); m != nil {
			ln = m[1] + m[2]
		} else if strings.Contains(ln, "'"+markerHead+"' '"+markerEnd) ||
			strings.Contains(ln, "'"+markerHead+"' '"+markerBegin) ||
			strings.Contains(ln, "'"+markerHead+"' + '") ||
			strings.Contains(ln, "$__al_ec") ||
			strings.Contains(ln, "$__al_ok") ||
			strings.Contains(ln, "[scriptblock]::Create(") ||
			strings.Contains(ln, markerHead+"^"+markerBegin) ||
			strings.Contains(ln, markerHead+"^^"+markerEnd) {
			continue
		}
		out = append(out, ln)
	}
	return out
}

// afterClear returns the lines of all that came after the mark. The line
// that was last at the mark is hidden as it was, and shown once it changed,
// as a prompt does when a command is typed after it (including readline \r
// horizontal scrolling on narrow fallback terminals). The buffer drops its
// oldest lines when full, so the marked line is looked for from where it
// was toward the start; once it is gone, every line is newer.
func afterClear(all []string, m clearMark) []string {
	if !m.set || m.count == 0 {
		return all
	}
	if m.count == 1 {
		if len(all) > 0 && all[0] == m.last {
			return all[1:]
		}
		return all
	}
	for i := min(m.count, len(all)) - 1; i >= 1; i-- {
		if all[i-1] != m.prev {
			continue
		}
		if all[i] == m.last {
			return all[i+1:]
		}
		return all[i:]
	}
	return all
}

func tail(lines []string, maxLines int) []string {
	if maxLines > 0 && len(lines) > maxLines {
		return lines[len(lines)-maxLines:]
	}
	return lines
}
