//go:build windows

package shell

import (
	"os/exec"
	"syscall"
)

func setRawCommandLine(cmd *exec.Cmd, line string) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: line}
}
