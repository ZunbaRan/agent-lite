//go:build darwin

package ptyterm

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

type winsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

func openPTY() (master *os.File, slave *os.File, err error) {
	mfd, err := syscall.Open("/dev/ptmx", syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("ptyterm: open /dev/ptmx: %w", err)
	}
	closeMaster := true
	defer func() {
		if closeMaster {
			_ = syscall.Close(mfd)
		}
	}()

	if err := ioctl(uintptr(mfd), syscall.TIOCPTYGRANT, 0); err != nil {
		return nil, nil, fmt.Errorf("ptyterm: TIOCPTYGRANT: %w", err)
	}
	if err := ioctl(uintptr(mfd), syscall.TIOCPTYUNLK, 0); err != nil {
		return nil, nil, fmt.Errorf("ptyterm: TIOCPTYUNLK: %w", err)
	}

	var nameBuf [128]byte
	if err := ioctl(uintptr(mfd), syscall.TIOCPTYGNAME, uintptr(unsafe.Pointer(&nameBuf[0]))); err != nil {
		return nil, nil, fmt.Errorf("ptyterm: TIOCPTYGNAME: %w", err)
	}
	nulIdx := bytes.IndexByte(nameBuf[:], 0)
	if nulIdx <= 0 {
		return nil, nil, fmt.Errorf("ptyterm: invalid slave pty name")
	}
	slavePath := string(nameBuf[:nulIdx])

	sfd, err := syscall.Open(slavePath, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("ptyterm: open slave %s: %w", slavePath, err)
	}

	closeMaster = false
	return os.NewFile(uintptr(mfd), "/dev/ptmx"), os.NewFile(uintptr(sfd), slavePath), nil
}

func setWinsize(fd uintptr, cols, rows int) error {
	ws := winsize{
		Row: uint16(rows),
		Col: uint16(cols),
	}
	if err := ioctl(fd, syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws))); err != nil {
		return fmt.Errorf("ptyterm: TIOCSWINSZ: %w", err)
	}
	return nil
}

func configureCmdPTY(cmd *exec.Cmd, slave *os.File) {
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0,
	}
}

func signalProcessGroup(pid int, sig syscall.Signal) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, sig)
}

func ioctl(fd, req, arg uintptr) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, arg)
	if errno != 0 {
		return errno
	}
	return nil
}
