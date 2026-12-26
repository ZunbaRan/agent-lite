//go:build !windows

package pigo

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// readPID waits for the hook to write a pid file and returns its contents.
func readPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil {
			if pid, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid file %s never written", path)
	return 0
}

// waitGone waits until pid no longer exists (zombies are reaped by init).
func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Logf("cleanup kill %d: %v", pid, err)
	}
	t.Fatalf("grandchild %d survived the hook", pid)
}

func TestHookTimeoutKillsProcessGroup(t *testing.T) {
	hm := newHookManager("", nil, nil)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	rule := hookRule{
		Event:     "PostToolUse",
		Name:      "slow",
		Command:   "sleep 30 & echo $! > '" + pidFile + "'; wait",
		TimeoutMs: 300,
	}
	start := time.Now()
	blocked, _ := hm.runHook(rule, "PostToolUse", "", hookStdinPayload{Event: "PostToolUse"})
	elapsed := time.Since(start)
	if blocked {
		t.Fatalf("timed-out hook must not block")
	}
	if elapsed > 300*time.Millisecond+hookWaitDelay+1500*time.Millisecond {
		t.Fatalf("hook took %v; the timeout did not bound it", elapsed)
	}
	recs := hm.LastTurnHooks()
	if len(recs) != 1 || !strings.Contains(recs[0].Error, "timed out") {
		t.Fatalf("want one timed-out record, got %+v", recs)
	}
	waitGone(t, readPID(t, pidFile))
}

func TestHookBackgroundGrandchildCannotHangPastWaitDelay(t *testing.T) {
	hm := newHookManager("", nil, nil)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	// The hook exits 0 at once, but its background child inherits stdout.
	rule := hookRule{
		Event:     "PostToolUse",
		Name:      "leaky",
		Command:   "sleep 30 & echo $! > '" + pidFile + "'; echo done",
		TimeoutMs: 20000,
	}
	start := time.Now()
	blocked, _ := hm.runHook(rule, "PostToolUse", "", hookStdinPayload{Event: "PostToolUse"})
	elapsed := time.Since(start)
	if blocked {
		t.Fatalf("successful hook must not block")
	}
	if elapsed > hookWaitDelay+2*time.Second {
		t.Fatalf("hook took %v; a grandchild holding the pipes kept Wait blocked", elapsed)
	}
	recs := hm.LastTurnHooks()
	if len(recs) != 1 || recs[0].Error != "" {
		t.Fatalf("want one successful record, got %+v", recs)
	}
	waitGone(t, readPID(t, pidFile))
}
