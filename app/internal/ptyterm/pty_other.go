//go:build !darwin

package ptyterm

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

var errUnsupportedPlatform = errors.New("ptyterm: interactive PTY is not supported on this platform")

func openPTY() (*os.File, *os.File, error) {
	return nil, nil, errUnsupportedPlatform
}

func setWinsize(uintptr, int, int) error {
	return errUnsupportedPlatform
}

func configureCmdPTY(*exec.Cmd, *os.File) {}

func signalProcessGroup(int, syscall.Signal) {}
