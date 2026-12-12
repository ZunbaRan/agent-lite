package ptyterm

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	// DefaultMaxLines is the default scrollback ring buffer capacity.
	DefaultMaxLines = 2000
	defaultCols     = 80
	defaultRows     = 24
)

var (
	// ErrClosed is returned when operating on a closed PTY session.
	ErrClosed = errors.New("ptyterm: session closed")
)

// Session manages a live interactive shell attached to a real pseudo-terminal.
type Session struct {
	mu       sync.RWMutex
	writeMu  sync.Mutex
	master   *os.File
	cmd      *exec.Cmd
	pid      int
	cwd      string
	running  bool
	closed   bool
	cols     int
	rows     int
	buf      *ansiLineBuffer
	onUpdate []func()

	readDone chan struct{}
	waitDone chan struct{}
}

// New spawns an interactive shell ($SHELL or /bin/zsh) inside a real PTY with
// TERM=xterm-256color.
func New(cwd string, env []string, cols, rows int) (*Session, error) {
	if cols <= 0 {
		cols = defaultCols
	}
	if rows <= 0 {
		rows = defaultRows
	}

	workDir := strings.TrimSpace(cwd)
	if workDir == "" {
		if wd, err := os.Getwd(); err == nil {
			workDir = wd
		} else if home, err := os.UserHomeDir(); err == nil {
			workDir = home
		}
	}

	shell := resolveShell()
	master, slave, err := openPTY()
	if err != nil {
		return nil, err
	}
	if err := setWinsize(master.Fd(), cols, rows); err != nil {
		_ = master.Close()
		_ = slave.Close()
		return nil, err
	}

	cmd := exec.Command(shell)
	cmd.Dir = workDir
	cmd.Env = buildEnv(env)
	configureCmdPTY(cmd, slave)

	if err := cmd.Start(); err != nil {
		_ = master.Close()
		_ = slave.Close()
		return nil, fmt.Errorf("ptyterm: start shell %s: %w", shell, err)
	}
	// Parent no longer needs the slave end once the child has inherited it.
	_ = slave.Close()

	s := &Session{
		master:   master,
		cmd:      cmd,
		pid:      cmd.Process.Pid,
		cwd:      workDir,
		running:  true,
		cols:     cols,
		rows:     rows,
		buf:      newAnsiLineBuffer(DefaultMaxLines),
		readDone: make(chan struct{}),
		waitDone: make(chan struct{}),
	}
	s.buf.onOSC7 = func(newCwd string) {
		if newCwd != "" {
			s.cwd = newCwd
		}
	}

	go s.readLoop()
	go s.waitLoop()

	return s, nil
}

// Write sends raw bytes to the PTY master.
func (s *Session) Write(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	s.mu.RLock()
	if s.closed || s.master == nil {
		s.mu.RUnlock()
		return ErrClosed
	}
	master := s.master
	s.mu.RUnlock()

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	_, err := master.Write(data)
	return err
}

// SendLine sends a command line terminated by carriage return (Enter).
func (s *Session) SendLine(cmd string) error {
	cmd = strings.TrimRight(cmd, "\r\n")
	return s.Write([]byte(cmd + "\r"))
}

// Interrupt sends Ctrl-C (ETX 0x03) to the active PTY foreground process.
func (s *Session) Interrupt() error {
	return s.Write([]byte{0x03})
}

// Resize updates the PTY terminal dimensions and notifies the foreground process
// group via TIOCSWINSZ / SIGWINCH.
func (s *Session) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("ptyterm: invalid size %dx%d", cols, rows)
	}
	s.mu.Lock()
	if s.closed || s.master == nil {
		s.mu.Unlock()
		return ErrClosed
	}
	master := s.master
	s.cols = cols
	s.rows = rows
	s.mu.Unlock()

	return setWinsize(master.Fd(), cols, rows)
}

// SnapshotLines returns up to maxLines most recent ANSI-cleaned display lines.
// If maxLines <= 0, all buffered lines are returned.
func (s *Session) SnapshotLines(maxLines int) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.buf.snapshot(maxLines)
}

// OnUpdate registers a callback fired whenever terminal output arrives or the
// session terminates. Callbacks are invoked outside internal locks.
func (s *Session) OnUpdate(fn func()) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.onUpdate = append(s.onUpdate, fn)
	s.mu.Unlock()
}

// Running reports whether the underlying shell process is still alive.
func (s *Session) Running() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

// Cwd returns the session's working directory (initial cwd or latest OSC-7 report).
func (s *Session) Cwd() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cwd
}

// Close terminates the shell process group, closes the PTY master, and waits
// briefly for cleanup so no child processes or goroutines leak. Safe to call multiple times.
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		<-s.waitDone
		<-s.readDone
		return nil
	}
	s.closed = true
	master := s.master
	pid := s.pid
	stillRunning := s.running
	s.mu.Unlock()

	var closeErr error
	if stillRunning {
		signalProcessGroup(pid, syscall.SIGHUP)
	}
	if master != nil {
		if err := master.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			closeErr = err
		}
	}

	// Wait gracefully for shell exit; escalate to SIGTERM then SIGKILL if needed.
	if !waitChan(s.waitDone, 400*time.Millisecond) {
		signalProcessGroup(pid, syscall.SIGTERM)
		if !waitChan(s.waitDone, 500*time.Millisecond) {
			signalProcessGroup(pid, syscall.SIGKILL)
			waitChan(s.waitDone, 2*time.Second)
		}
	}
	waitChan(s.readDone, 1*time.Second)
	return closeErr
}

func (s *Session) readLoop() {
	defer close(s.readDone)
	tmp := make([]byte, 4096)
	for {
		n, err := s.master.Read(tmp)
		if n > 0 {
			s.mu.Lock()
			s.buf.write(tmp[:n])
			cbs := append([]func(){}, s.onUpdate...)
			s.mu.Unlock()
			for _, cb := range cbs {
				cb()
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, os.ErrClosed) || errors.Is(err, syscall.EIO) {
				return
			}
			return
		}
	}
}

func (s *Session) waitLoop() {
	defer close(s.waitDone)
	_ = s.cmd.Wait()

	s.mu.Lock()
	s.running = false
	cbs := append([]func(){}, s.onUpdate...)
	s.mu.Unlock()

	for _, cb := range cbs {
		cb()
	}
}

func waitChan(ch <-chan struct{}, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

func resolveShell() string {
	if sh := strings.TrimSpace(os.Getenv("SHELL")); sh != "" {
		if fi, err := os.Stat(sh); err == nil && !fi.IsDir() {
			return sh
		}
	}
	if fi, err := os.Stat("/bin/zsh"); err == nil && !fi.IsDir() {
		return "/bin/zsh"
	}
	return "/bin/sh"
}

func buildEnv(extra []string) []string {
	merged := make([]string, 0, len(os.Environ())+len(extra)+2)
	hasTermInExtra := false
	for _, kv := range extra {
		if strings.HasPrefix(kv, "TERM=") {
			hasTermInExtra = true
			break
		}
	}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TERM=") {
			continue
		}
		merged = append(merged, kv)
	}
	if !hasTermInExtra {
		merged = append(merged, "TERM=xterm-256color")
	}
	merged = append(merged, extra...)
	return merged
}

// ansiLineBuffer is a streaming VT100/ANSI parser that strips terminal escape
// sequences and maintains a bounded ring buffer of clean display lines.
type ansiLineBuffer struct {
	maxLines int
	lines    []string
	cur      []rune
	col      int

	state   parseState
	oscBuf  []byte
	utf8Buf []byte
	onOSC7  func(string)
}

type parseState int

const (
	stateNormal parseState = iota
	stateESC
	stateCSI
	stateOSC
	stateOSCESC
	stateDCS
	stateDCSESC
	stateCharset
)

func newAnsiLineBuffer(maxLines int) *ansiLineBuffer {
	if maxLines <= 0 {
		maxLines = DefaultMaxLines
	}
	return &ansiLineBuffer{
		maxLines: maxLines,
		lines:    make([]string, 0, 128),
	}
}

func (b *ansiLineBuffer) write(p []byte) {
	// Combine any pending incomplete UTF-8 bytes with p when in stateNormal.
	if len(b.utf8Buf) > 0 {
		combined := make([]byte, 0, len(b.utf8Buf)+len(p))
		combined = append(combined, b.utf8Buf...)
		combined = append(combined, p...)
		b.utf8Buf = b.utf8Buf[:0]
		p = combined
	}

	i := 0
	for i < len(p) {
		c := p[i]
		switch b.state {
		case stateNormal:
			switch c {
			case 0x1b: // ESC
				b.state = stateESC
				i++
			case '\r':
				b.col = 0
				i++
			case '\n':
				b.commitLine()
				i++
			case '\b':
				if b.col > 0 {
					b.col--
				}
				i++
			case '\t':
				nextTab := ((b.col / 8) + 1) * 8
				for b.col < nextTab {
					b.putRune(' ')
				}
				i++
			case 0x07, 0x00, 0x0e, 0x0f, 0x7f:
				i++
			default:
				if c < 0x20 {
					i++
					continue
				}
				if c < 0x80 {
					b.putRune(rune(c))
					i++
					continue
				}
				// Decode multi-byte UTF-8 rune cleanly across chunk boundaries.
				if !utf8.FullRune(p[i:]) {
					b.utf8Buf = append(b.utf8Buf, p[i:]...)
					return
				}
				r, size := utf8.DecodeRune(p[i:])
				b.putRune(r)
				i += size
			}

		case stateESC:
			i++
			switch c {
			case '[':
				b.state = stateCSI
			case ']':
				b.state = stateOSC
				b.oscBuf = b.oscBuf[:0]
			case 'P', 'X', '^', '_':
				b.state = stateDCS
			case '(', ')', '*', '+':
				b.state = stateCharset
			default:
				// 2-byte ESC sequence complete.
				b.state = stateNormal
			}

		case stateCharset:
			// Consume single charset designator byte.
			i++
			b.state = stateNormal

		case stateCSI:
			i++
			// Final byte of CSI sequence is in 0x40..0x7E.
			if c >= 0x40 && c <= 0x7e {
				if c == 'K' {
					// Erase to end of line: truncate from current cursor.
					if b.col < len(b.cur) {
						b.cur = b.cur[:b.col]
					}
				}
				b.state = stateNormal
			}

		case stateOSC:
			i++
			switch c {
			case 0x07: // BEL terminates OSC
				b.handleOSC(string(b.oscBuf))
				b.oscBuf = b.oscBuf[:0]
				b.state = stateNormal
			case 0x1b:
				b.state = stateOSCESC
			default:
				if len(b.oscBuf) < 1024 {
					b.oscBuf = append(b.oscBuf, c)
				}
			}

		case stateOSCESC:
			i++
			if c == '\\' {
				b.handleOSC(string(b.oscBuf))
				b.oscBuf = b.oscBuf[:0]
				b.state = stateNormal
			} else {
				b.state = stateOSC
			}

		case stateDCS:
			i++
			if c == 0x1b {
				b.state = stateDCSESC
			}

		case stateDCSESC:
			i++
			if c == '\\' {
				b.state = stateNormal
			} else {
				b.state = stateDCS
			}
		}
	}
}

func (b *ansiLineBuffer) handleOSC(payload string) {
	// Parse OSC 7 working directory reports: "7;file://hostname/path"
	if !strings.HasPrefix(payload, "7;") || b.onOSC7 == nil {
		return
	}
	raw := strings.TrimPrefix(payload, "7;")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "file" || u.Path == "" {
		return
	}
	if decoded, err := url.PathUnescape(u.Path); err == nil && decoded != "" {
		b.onOSC7(decoded)
	}
}

func (b *ansiLineBuffer) putRune(r rune) {
	if b.col < len(b.cur) {
		b.cur[b.col] = r
	} else {
		for len(b.cur) < b.col {
			b.cur = append(b.cur, ' ')
		}
		b.cur = append(b.cur, r)
	}
	b.col++
}

func (b *ansiLineBuffer) commitLine() {
	line := strings.TrimRight(string(b.cur), " ")
	b.lines = append(b.lines, line)
	if len(b.lines) > b.maxLines {
		excess := len(b.lines) - b.maxLines
		copy(b.lines, b.lines[excess:])
		b.lines = b.lines[:b.maxLines]
	}
	b.cur = b.cur[:0]
	b.col = 0
}

func (b *ansiLineBuffer) snapshot(maxLines int) []string {
	total := len(b.lines)
	curLine := strings.TrimRight(string(b.cur), " ")
	hasCur := len(curLine) > 0
	if hasCur {
		total++
	}
	if total == 0 {
		return nil
	}

	limit := total
	if maxLines > 0 && maxLines < limit {
		limit = maxLines
	}

	out := make([]string, 0, limit)
	start := total - limit
	for idx := start; idx < total; idx++ {
		if idx < len(b.lines) {
			out = append(out, b.lines[idx])
		} else if hasCur {
			out = append(out, curLine)
		}
	}
	return out
}
