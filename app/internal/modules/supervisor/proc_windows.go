//go:build windows

package supervisor

import (
	"errors"
	"os"
	"os/exec"

	"agentlite/internal/proctree"
)

const systemPath = `C:\Windows\System32;C:\Windows`

func configureProcess(cmd *exec.Cmd) { proctree.HideConsole(cmd) }

// signalGroup ends child and its descendants. Windows has no gentler signal
// for a process without a window, so force makes no difference: the
// cooperative stop is the sidecar's /shutdown.
func signalGroup(child *os.Process, force bool) error {
	err := proctree.Kill(child)
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
