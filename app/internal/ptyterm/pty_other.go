//go:build !darwin && !windows

package ptyterm

import "errors"

var errUnsupportedPlatform = errors.New("ptyterm: interactive PTY is not supported on this platform")

func startTerminal(string, []string, int, int) (terminal, error) {
	return nil, errUnsupportedPlatform
}
