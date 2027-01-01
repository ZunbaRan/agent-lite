//go:build !unix && !windows

package supervisor

import (
	"errors"
	"os"
	"os/exec"
)

const systemPath = ""

func configureProcess(cmd *exec.Cmd) {}

func signalGroup(child *os.Process, force bool) error {
	err := child.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
