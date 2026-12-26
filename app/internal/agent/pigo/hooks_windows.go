//go:build windows

package pigo

import (
	"os"
	"os/exec"
)

// configureHookProcessGroup makes context cancellation kill the hook process.
// Windows has no POSIX process groups; cmd.WaitDelay (set by the caller)
// still bounds how long a grandchild holding the output pipes can delay Wait.
func configureHookProcessGroup(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return killHookProcessGroup(cmd) }
}

// killHookProcessGroup kills the hook process. It returns os.ErrProcessDone
// when the process has already exited.
func killHookProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return os.ErrProcessDone
	}
	return cmd.Process.Kill()
}
