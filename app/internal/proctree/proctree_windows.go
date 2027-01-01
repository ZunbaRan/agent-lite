//go:build windows

package proctree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// killTimeout bounds taskkill, so that a stuck one never blocks its caller.
const killTimeout = 5 * time.Second

// HideConsole keeps a console program started by this windowed app from
// flashing a console window.
func HideConsole(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

// Kill ends p and its descendants, or p alone when taskkill fails. It
// returns os.ErrProcessDone when p has been waited for: its pid may already
// be another process's.
func Kill(p *os.Process) error {
	if p == nil {
		return os.ErrProcessDone
	}
	// Windows delivers no signal 0, and a process whose handle was released by
	// Wait reports os.ErrProcessDone or syscall.EINVAL before touching any PID.
	if err := p.Signal(syscall.Signal(0)); errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.EINVAL) {
		return os.ErrProcessDone
	}
	if KillPID(p.Pid) == nil {
		return nil
	}
	if err := p.Kill(); errors.Is(err, syscall.EINVAL) {
		return os.ErrProcessDone
	} else {
		return err
	}
}

// KillPID ends the process pid and its descendants with taskkill. The caller
// must hold a handle to the process, which keeps its pid from being reused.
func KillPID(pid int) error {
	if pid <= 0 {
		return os.ErrProcessDone
	}
	ctx, cancel := context.WithTimeout(context.Background(), killTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, taskkillPath(), "/T", "/F", "/PID", strconv.Itoa(pid))
	HideConsole(cmd)
	return cmd.Run()
}

func taskkillPath() string {
	if dir, err := windows.GetSystemDirectory(); err == nil {
		return filepath.Join(dir, "taskkill.exe")
	}
	return "taskkill"
}
