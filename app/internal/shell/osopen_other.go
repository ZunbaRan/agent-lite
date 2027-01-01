//go:build !windows

package shell

import "os/exec"

// setRawCommandLine does nothing: only Windows passes a program one string.
func setRawCommandLine(*exec.Cmd, string) {}
