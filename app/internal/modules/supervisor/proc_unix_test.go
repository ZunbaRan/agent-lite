//go:build darwin || linux

package supervisor

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The grandchild holds an advisory lock until death. Unlike polling kill(0),
// this also works on systems that reap orphaned zombies slowly.
func init() {
	if os.Getenv("SUPERVISOR_TEST_DESCENDANT") == "1" {
		signal.Ignore(syscall.SIGTERM)
		file, err := os.Create("descendant.lock")
		if err != nil || syscall.Flock(int(file.Fd()), syscall.LOCK_EX) != nil {
			os.Exit(2)
		}
		if err := os.WriteFile("descendant.ready", nil, 0600); err != nil {
			os.Exit(2)
		}
		time.Sleep(30 * time.Second)
		file.Close()
		os.Exit(0)
	}
	spawnDescendant = func(t *testing.T, data string) {
		signal.Ignore(syscall.SIGTERM)
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe)
		cmd.Dir = data
		cmd.Env = []string{"SUPERVISOR_TEST_DESCENDANT=1"}
		cmd.Stdout = os.Stdout // A surviving grandchild would keep the pipe open.
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for {
			if _, err := os.Stat(filepath.Join(data, "descendant.ready")); err == nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func TestProcessGroupCleanup(t *testing.T) {
	for _, id := range []string{"stubborn", "orphan"} {
		t.Run(id, func(t *testing.T) {
			s, spec := fixture(t, id, SupervisorConfig{ShutdownTimeout: 75 * time.Millisecond})
			if _, _, err := s.EnsureRunning(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(filepath.Join(spec.DataDir, "descendant.lock"))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			lock := func() error { return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }
			if !errors.Is(lock(), syscall.EWOULDBLOCK) {
				t.Fatal("descendant not holding lock")
			}
			if id == "stubborn" {
				if err := s.Stop(id); err != nil {
					t.Fatal(err)
				}
				assertShutdown(t, spec)
			} else {
				if _, err := s.InvokeAction(t.Context(), spec, "crash", nil); err == nil {
					t.Fatal("expected crash")
				}
				waitState(t, s, id, "failed")
			}
			end := time.Now().Add(2 * time.Second)
			for {
				if err := lock(); err == nil {
					break
				} else if time.Now().After(end) {
					t.Fatalf("descendant survived: %v", err)
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
}
