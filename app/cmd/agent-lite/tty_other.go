//go:build !darwin && !linux && !windows

package main

import "os"

func disableEcho(*os.File) (restore func(), err error) { return nil, errNoTerminal }
