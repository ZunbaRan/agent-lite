//go:build windows

package ptyterm

import (
	"errors"
	"slices"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

func TestConPTYRunsCommandsAndCloses(t *testing.T) {
	s, err := New(t.TempDir(), nil, 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(s.pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)

	if err := s.Resize(120, 40); err != nil {
		t.Fatal(err)
	}
	// One of these expands in PowerShell, the other in cmd.exe, and neither
	// in the echo of what was typed.
	if err := s.SendLine("echo pty-%OS%-$env:OS"); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, s, "Windows_NT", 20*time.Second)

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if s.Running() {
		t.Fatal("still running after Close")
	}
	if err := s.SendLine("x"); !errors.Is(err, ErrClosed) {
		t.Fatalf("SendLine after Close: %v", err)
	}
	if ev, err := windows.WaitForSingleObject(process, 2000); err != nil || ev != windows.WAIT_OBJECT_0 {
		t.Fatalf("the shell outlived Close: %v %v", ev, err)
	}
}

func TestConPTYEndsWhenTheShellExits(t *testing.T) {
	s, err := New(t.TempDir(), nil, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SendLine("exit"); err != nil {
		t.Fatal(err)
	}
	for _, done := range []chan struct{}{s.waitDone, s.readDone} {
		if !waitChan(done, 20*time.Second) {
			t.Fatal("the session did not end with its shell")
		}
	}
}

func TestEnvironmentBlock(t *testing.T) {
	block, err := environmentBlock([]string{"Path=a", "B=1", "PATH=b", `=C:=C:\x`, "junk"})
	if err != nil {
		t.Fatal(err)
	}
	want := utf16.Encode([]rune("=C:=C:\\x\x00B=1\x00PATH=b\x00\x00"))
	if !slices.Equal(block, want) {
		t.Fatalf("got %q", string(utf16.Decode(block)))
	}
	if _, err := environmentBlock([]string{"A=\x00"}); err == nil {
		t.Fatal("a NUL must be refused")
	}
}
