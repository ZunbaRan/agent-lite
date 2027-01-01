//go:build darwin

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
