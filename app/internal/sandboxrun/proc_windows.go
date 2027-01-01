//go:build windows

package sandboxrun

import (
	"os/exec"

	"agentlite/internal/proctree"
)

// configureProcessGroup makes context cancellation end the command and every
// process it started. cmd must come from exec.CommandContext.
func configureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	proctree.HideConsole(cmd)
	cmd.Cancel = func() error { return killProcessTree(cmd) }
}

func killProcessTree(cmd *exec.Cmd) error { return proctree.Kill(cmd.Process) }
