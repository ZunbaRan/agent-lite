//go:build windows

package sandboxrun

import "os/exec"

func configureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
}
