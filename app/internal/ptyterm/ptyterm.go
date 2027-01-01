package ptyterm

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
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

// terminal is a shell attached to the system's pseudo-terminal: a Unix PTY or
// a Windows pseudo console (ConPTY).
type terminal interface {
	// Read returns the terminal's output, and an error once it has ended.
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	Resize(cols, rows int) error
	Pid() int
	// Wait returns when the shell has exited. It is called once.
	Wait() error

	// Session.Close calls these in order, and the next of terminate and kill
	// only when the shell outlives the one before.

	// hangup closes the terminal, which ends Read; running tells whether the
	// shell still is.
	hangup(running bool) error
	terminate()
	kill()
	// release frees what is left, after Wait and Read have returned or have
	// been given up on.
	release()
}

// Session manages a live interactive shell attached to a real pseudo-terminal.
type Session struct {
	mu       sync.RWMutex
	writeMu  sync.Mutex
	term     terminal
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

// New spawns an interactive shell inside a real pseudo-terminal with
// TERM=xterm-256color: $SHELL or /bin/zsh, and on Windows PowerShell or
// cmd.exe.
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

	term, err := startTerminal(workDir, buildEnv(env), cols, rows)
	if err != nil {
		return nil, err
	}

	s := &Session{
		term:     term,
		pid:      term.Pid(),
		cwd:      workDir,
		running:  true,
		cols:     cols,
		rows:     rows,
		buf:      newAnsiLineBuffer(DefaultMaxLines),
		readDone: make(chan struct{}),
		waitDone: make(chan struct{}),
	}
	if runtime.GOOS == "windows" {
		s.buf.screenRows = rows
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

// Write sends raw bytes to the terminal.
func (s *Session) Write(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		return ErrClosed
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	_, err := s.term.Write(data)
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

// Resize updates the terminal's dimensions and lets the program in it know.
func (s *Session) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("ptyterm: invalid size %dx%d", cols, rows)
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	s.cols = cols
	s.rows = rows
	if s.buf.screenRows > 0 {
		s.buf.screenRows = rows
	}
	s.mu.Unlock()

	return s.term.Resize(cols, rows)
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

// Close ends the shell and what it started, closes the terminal, and waits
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
	stillRunning := s.running
	s.mu.Unlock()

	closeErr := s.term.hangup(stillRunning)
	// Wait gracefully for shell exit; escalate if needed.
	if !waitChan(s.waitDone, 400*time.Millisecond) {
		s.term.terminate()
		if !waitChan(s.waitDone, 500*time.Millisecond) {
			s.term.kill()
			waitChan(s.waitDone, 2*time.Second)
		}
	}
	waitChan(s.readDone, 1*time.Second)
	s.term.release()
	return closeErr
}

func (s *Session) readLoop() {
	defer close(s.readDone)
	tmp := make([]byte, 4096)
	for {
		n, err := s.term.Read(tmp)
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
			return
		}
	}
}

func (s *Session) waitLoop() {
	defer close(s.waitDone)
	_ = s.term.Wait()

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

	// screenRows is the screen's height when the terminal draws it by moving
	// the cursor, as ConPTY does where a Unix PTY passes on spaces and
	// newlines. Zero leaves cursor movements out. row is the cursor's row
	// then, from 0.
	screenRows int
	row        int
	csiBuf     []byte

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
				b.csiBuf = b.csiBuf[:0]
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
				} else if b.screenRows > 0 {
					b.moveCursor(c, string(b.csiBuf))
				}
				b.state = stateNormal
			} else if len(b.csiBuf) < 32 {
				b.csiBuf = append(b.csiBuf, c)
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
		b.onOSC7(osc7Dir(runtime.GOOS, decoded))
	}
}

// osc7Dir is the directory a file URL's path names on goos: Windows paths
// have a slash before the drive ("/C:/Users").
func osc7Dir(goos, path string) string {
	if goos == "windows" && len(path) >= 3 && path[0] == '/' && path[2] == ':' {
		return strings.ReplaceAll(path[1:], "/", `\`)
	}
	return path
}

// moveCursor follows the cursor movements ConPTY draws lines with. Lines
// already finished are never changed: a move up starts a new one.
func (b *ansiLineBuffer) moveCursor(final byte, params string) {
	arg := func(i int) int { // 1 when left out, as all of these default to
		fields := strings.Split(params, ";")
		if i < len(fields) {
			if n, err := strconv.Atoi(fields[i]); err == nil && n > 0 {
				return min(n, 1<<15)
			}
		}
		return 1
	}
	switch final {
	case 'C': // forward
		b.col += arg(0)
	case 'D': // back
		b.col = max(0, b.col-arg(0))
	case 'G': // to column
		b.col = arg(0) - 1
	case 'X': // erase characters
		for i := b.col; i < min(len(b.cur), b.col+arg(0)); i++ {
			b.cur[i] = ' '
		}
	case 'H', 'f': // to row and column
		row, col := min(arg(0), b.screenRows)-1, arg(1)-1
		for b.row < row {
			b.commitLine()
		}
		if row < b.row {
			if len(b.cur) > 0 {
				b.commitLine()
			}
			b.row = row
		}
		b.col = col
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
	if b.row < b.screenRows-1 { // the last row scrolls
		b.row++
	}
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
