package ptyterm

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func waitForOutput(t *testing.T, s *Session, needle string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		lines := s.SnapshotLines(200)
		joined := strings.Join(lines, "\n")
		if strings.Contains(joined, needle) {
			return joined
		}
		time.Sleep(25 * time.Millisecond)
	}
	lines := s.SnapshotLines(200)
	t.Fatalf("timed out waiting for %q in PTY output; got:\n%s", needle, strings.Join(lines, "\n"))
	return ""
}

func TestSessionInteractiveCommandsAndCleanup(t *testing.T) {
	tmpDir := t.TempDir()
	resolvedTmp, err := filepath.EvalSymlinks(tmpDir)
	if err != nil {
		resolvedTmp = tmpDir
	}

	s, err := New(tmpDir, []string{"PS1=TESTPROMPT$ "}, 100, 30)
	if err != nil {
		t.Fatalf("New PTY session failed: %v", err)
	}
	pid := s.pid

	var updates atomic.Int32
	s.OnUpdate(func() {
		updates.Add(1)
		// Ensure calling SnapshotLines / Running inside callback does not deadlock.
		_ = s.Running()
		_ = s.SnapshotLines(5)
	})

	if !s.Running() {
		t.Fatalf("expected session to be running")
	}
	if s.Cwd() != tmpDir {
		t.Fatalf("unexpected initial Cwd: got %q want %q", s.Cwd(), tmpDir)
	}

	if err := s.Resize(120, 40); err != nil {
		t.Fatalf("Resize failed: %v", err)
	}

	// Execute echo command.
	if err := s.SendLine("echo PTY_OK_12345"); err != nil {
		t.Fatalf("SendLine echo failed: %v", err)
	}
	out := waitForOutput(t, s, "PTY_OK_12345", 5*time.Second)
	if strings.ContainsRune(out, 0x1b) {
		t.Fatalf("expected ANSI-stripped output without ESC bytes, got:\n%q", out)
	}
	if updates.Load() == 0 {
		t.Fatalf("expected OnUpdate callback to fire at least once")
	}

	// Execute pwd command and verify working directory matches.
	if err := s.SendLine("pwd"); err != nil {
		t.Fatalf("SendLine pwd failed: %v", err)
	}
	waitForOutput(t, s, filepath.Base(resolvedTmp), 5*time.Second)

	// Start a blocking sleep and interrupt it with Ctrl-C.
	if err := s.SendLine("sleep 30"); err != nil {
		t.Fatalf("SendLine sleep failed: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := s.Interrupt(); err != nil {
		t.Fatalf("Interrupt failed: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := s.SendLine("echo AFTER_CTRL_C_777"); err != nil {
		t.Fatalf("SendLine after interrupt failed: %v", err)
	}
	waitForOutput(t, s, "AFTER_CTRL_C_777", 5*time.Second)

	// Clean Close() with zero leaked child processes.
	if err := s.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	// Second Close() must be idempotent.
	if err := s.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
	if s.Running() {
		t.Fatalf("expected Running() == false after Close()")
	}
	if err := s.SendLine("echo should-fail"); err != ErrClosed {
		t.Fatalf("expected ErrClosed after Close(), got %v", err)
	}

	// Verify child PID no longer exists.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			if err == syscall.ESRCH || os.IsNotExist(err) {
				return
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("child shell process pid=%d appears to have leaked after Close()", pid)
}

func TestAnsiLineBufferStrippingAndRing(t *testing.T) {
	b := newAnsiLineBuffer(3)
	var reportedCwd string
	b.onOSC7 = func(p string) { reportedCwd = p }

	// Feed split ANSI CSI colors, OSC title, OSC 7 cwd, carriage return overwrite, and UTF-8 split across writes.
	chunks := [][]byte{
		[]byte("\x1b[1;32mhello\x1b["),
		[]byte("0m world\r\n"),
		[]byte("\x1b]0;Window Title\x07\x1b]7;file://localhost/tmp/my%20dir\x1b\\"),
		[]byte("progress 10%\rprogress 100%\n"),
		[]byte("中文"),
		[]byte{0xe6, 0xb5}, // first 2 bytes of '测'
		[]byte{0x8b, '\n'}, // last byte of '测' + newline
		[]byte("line4\n"),
		[]byte("tail"),
	}
	for _, c := range chunks {
		b.write(c)
	}

	if reportedCwd != "/tmp/my dir" {
		t.Fatalf("OSC-7 cwd mismatch: got %q want %q", reportedCwd, "/tmp/my dir")
	}

	got := b.snapshot(10)
	// Max stored completed lines = 3 ("progress 100%", "中文测", "line4") + partial "tail"
	want := []string{"progress 100%", "中文测", "line4", "tail"}
	if len(got) != len(want) {
		t.Fatalf("snapshot len mismatch: got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("line %d mismatch: got %q want %q", i, got[i], want[i])
		}
	}

	limited := b.snapshot(2)
	if len(limited) != 2 || limited[0] != "line4" || limited[1] != "tail" {
		t.Fatalf("limited snapshot mismatch: got %v", limited)
	}
}
