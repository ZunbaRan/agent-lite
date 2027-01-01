//go:build !windows

package pigo

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// hookCommand runs a hook's command line in the shell.
func hookCommand(ctx context.Context, command string) *exec.Cmd {
	return exec.CommandContext(ctx, "/bin/sh", "-c", command)
}

// configureHookProcessGroup starts the hook in its own process group and
// makes context cancellation (timeout) kill the whole group, so grandchildren
// spawned by `sh -c` cannot outlive the hook or keep its output pipes open.
// cmd must come from exec.CommandContext.
func configureHookProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error { return killHookProcessGroup(cmd) }
}

// killHookProcessGroup sends SIGKILL to the hook's process group (whose id is
// the hook's pid, since it was started with Setpgid). It returns an error
// wrapping os.ErrProcessDone when nothing in the group is left.
func killHookProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return os.ErrProcessDone
	}
	pid := cmd.Process.Pid
	if pid <= 0 {
		return os.ErrProcessDone
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	return nil
}
