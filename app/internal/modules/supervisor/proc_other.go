//go:build !unix

package supervisor

import (
	"errors"
	"os"
	"os/exec"
)

const systemPath = `C:\Windows\System32;C:\Windows`

func configureProcess(cmd *exec.Cmd) {}

func signalGroup(child *os.Process, force bool) error {
	err := child.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
