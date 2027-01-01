//go:build windows

package pigo

import (
	"context"
	"os"
	"os/exec"
	"syscall"

	"agentlite/internal/proctree"
)

// hookCommand runs a hook's command line in PowerShell, or in cmd.exe where
// there is none.
func hookCommand(ctx context.Context, command string) *exec.Cmd {
	if ps, err := exec.LookPath("powershell.exe"); err == nil {
		return exec.CommandContext(ctx, ps, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", powershellHookScript(command))
	}
	// cmd.exe does not read the usual argument quoting: with /s it strips
	// the outer quotes and takes what is between them as it is.
	cmd := exec.CommandContext(ctx, "cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /s /c "` + command + `"`}
	return cmd
}

// configureHookProcessGroup makes context cancellation kill the hook and
// everything it started; cmd.WaitDelay (set by the caller) bounds how long a
// survivor holding the output pipes can delay Wait.
func configureHookProcessGroup(cmd *exec.Cmd) {
	proctree.HideConsole(cmd)
	cmd.Cancel = func() error { return killHookProcessGroup(cmd) }
}

// killHookProcessGroup kills the hook's process tree with taskkill, or the
// hook alone if that fails. It returns os.ErrProcessDone when the process
// has already been waited for.
func killHookProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return os.ErrProcessDone
	}
	return proctree.Kill(cmd.Process)
}
