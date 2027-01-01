//go:build windows

package proctree

import (
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestKillEndsTheWholeTree(t *testing.T) {
	// cmd starts ping, which holds the output pipe until it ends.
	cmd := exec.Command("cmd.exe", "/d", "/c", "ping -n 60 127.0.0.1")
	HideConsole(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	if _, err := out.Read(buf); err != nil {
		t.Fatal(err)
	}
	if err := Kill(cmd.Process); err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, err := out.Read(buf); err != nil {
				return
			}
		}
	}()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("a descendant survived")
	}
	_ = cmd.Wait()
	if err := Kill(cmd.Process); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("killing a process waited for: %v", err)
	}
}
