package applog

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitWriteRotateAndTail(t *testing.T) {
	dir := t.TempDir()
	paths, err := Init(Options{
		Dir:          dir,
		MaxBytes:     512,
		MaxBackups:   2,
		Debug:        true,
		CaptureCrash: false,
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer Close()

	if paths.AppLog != filepath.Join(dir, "agent-lite.log") {
		t.Fatalf("unexpected AppLog path: %q", paths.AppLog)
	}

	Info("boot", "started", "version", "0.8.6", "pid", 1234)
	Debug("ui", "mode_switch", "from", "board", "to", "chat")
	log.Printf("mygo slow frame: 18.4ms layout=6.1ms paint=5.2ms")

	recent := RecentLines(10)
	if len(recent) < 3 {
		t.Fatalf("expected >= 3 recent lines, got %d: %v", len(recent), recent)
	}
	joined := strings.Join(recent, "\n")
	if !strings.Contains(joined, "[INFO] [boot] started version=0.8.6 pid=1234") {
		t.Fatalf("missing structured boot line:\n%s", joined)
	}
	if !strings.Contains(joined, "[mygo] mygo slow frame: 18.4ms") {
		t.Fatalf("std log bridge did not capture mygo frame stats:\n%s", joined)
	}

	// Trigger rotation (>512 bytes)
	for i := 0; i < 20; i++ {
		Info("chat", "turn_done", "turn", i, "note", "rotating-log-payload-0123456789")
	}
	if _, err := os.Stat(paths.AppLog + ".1"); err != nil {
		t.Fatalf("expected rotated backup file %s.1: %v", paths.AppLog, err)
	}

	_, tail, err := ReadTail(dir, false, 5)
	if err != nil || len(tail) == 0 {
		t.Fatalf("ReadTail failed: err=%v lines=%v", err, tail)
	}
}

func TestLogPanicWritesCrashLog(t *testing.T) {
	dir := t.TempDir()
	paths, err := Init(Options{
		Dir:          dir,
		CaptureCrash: false,
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer Close()

	LogPanic("test-worker", "synthetic boom")
	_, lines, err := ReadTail(dir, true, 20)
	if err != nil {
		t.Fatalf("ReadTail crash: %v", err)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "synthetic boom") || !strings.Contains(joined, "PANIC RECOVERED") {
		t.Fatalf("crash.log missing panic stack (%s):\n%s", paths.CrashLog, joined)
	}
}
