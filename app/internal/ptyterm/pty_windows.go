//go:build windows

package ptyterm

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"agentlite/internal/proctree"
)

// conPTY is a shell on a Windows pseudo console (Windows 10 1809 and later).
type conPTY struct {
	pid     int
	process windows.Handle
	exited  atomic.Bool // Wait is done with process

	// consoleMu guards console against a Resize after it has been closed.
	consoleMu     sync.Mutex
	console       windows.Handle
	consoleClosed bool

	// Each pipe's lock is held for the length of a call on it, so that
	// release never closes a handle in use.
	inMu, outMu sync.Mutex
	in, out     windows.Handle
	released    atomic.Bool
}

func startTerminal(dir string, env []string, cols, rows int) (_ terminal, err error) {
	// Everything opened is closed again unless the shell starts.
	var opened []windows.Handle
	defer func() {
		if err != nil {
			for _, h := range opened {
				_ = windows.CloseHandle(h)
			}
		}
	}()
	pipe := func() (r, w windows.Handle, err error) {
		if err := windows.CreatePipe(&r, &w, nil, 0); err != nil {
			return 0, 0, fmt.Errorf("ptyterm: create pipe: %w", err)
		}
		opened = append(opened, r, w)
		return r, w, nil
	}
	inRead, inWrite, err := pipe()
	if err != nil {
		return nil, err
	}
	outRead, outWrite, err := pipe()
	if err != nil {
		return nil, err
	}
	for _, h := range []windows.Handle{inWrite, outRead} {
		if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
			return nil, fmt.Errorf("ptyterm: keep pipe from children: %w", err)
		}
	}

	var console windows.Handle
	if err := windows.CreatePseudoConsole(consoleSize(cols, rows), inRead, outWrite, 0, &console); err != nil {
		return nil, fmt.Errorf("ptyterm: create pseudo console: %w", err)
	}
	proc, err := startInConsole(console, dir, env)
	// The console has its own copies of its ends. Ours must go, or the
	// output never ends.
	_ = windows.CloseHandle(inRead)
	_ = windows.CloseHandle(outWrite)
	opened = []windows.Handle{inWrite, outRead}
	if err != nil {
		// Without a reader, closing the console can wait for its output to
		// be drained: end the pipe first.
		_ = windows.CloseHandle(outRead)
		opened = []windows.Handle{inWrite}
		windows.ClosePseudoConsole(console)
		return nil, err
	}
	return &conPTY{
		pid:     int(proc.ProcessId),
		process: proc.Process,
		console: console,
		in:      inWrite,
		out:     outRead,
	}, nil
}

// startInConsole starts the shell attached to console.
func startInConsole(console windows.Handle, dir string, env []string) (windows.ProcessInformation, error) {
	var proc windows.ProcessInformation
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return proc, fmt.Errorf("ptyterm: process attributes: %w", err)
	}
	defer attrs.Delete()
	// This attribute's value is the console handle itself, not its address.
	// Reading the word as a pointer keeps vet from taking it for arithmetic.
	value := *(*unsafe.Pointer)(unsafe.Pointer(&console))
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, value, unsafe.Sizeof(console)); err != nil {
		return proc, fmt.Errorf("ptyterm: attach pseudo console: %w", err)
	}

	argv := resolveShell()
	app, err := windows.UTF16PtrFromString(argv[0])
	if err != nil {
		return proc, err
	}
	cmdLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	if err != nil {
		return proc, err
	}
	var cwd *uint16
	if dir != "" {
		if cwd, err = windows.UTF16PtrFromString(dir); err != nil {
			return proc, err
		}
	}
	block, err := environmentBlock(env)
	if err != nil {
		return proc, err
	}

	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	// Null standard handles: otherwise a shell started while this process
	// has redirected ones would use those and not the console.
	si.Flags = windows.STARTF_USESTDHANDLES
	const flags = windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT
	if err := windows.CreateProcess(app, cmdLine, nil, nil, false, flags, &block[0], cwd, &si.StartupInfo, &proc); err != nil {
		return proc, fmt.Errorf("ptyterm: start shell %s: %w", argv[0], err)
	}
	_ = windows.CloseHandle(proc.Thread)
	return proc, nil
}

// consoleSize is cols by rows within what a console can have.
func consoleSize(cols, rows int) windows.Coord {
	const most = 1<<15 - 1
	return windows.Coord{X: int16(min(max(cols, 1), most)), Y: int16(min(max(rows, 1), most))}
}

func (p *conPTY) Pid() int { return p.pid }

func (p *conPTY) Read(buf []byte) (int, error) {
	p.outMu.Lock()
	defer p.outMu.Unlock()
	if p.released.Load() {
		return 0, os.ErrClosed
	}
	var n uint32
	if err := windows.ReadFile(p.out, buf, &n, nil); err != nil {
		if errors.Is(err, windows.ERROR_BROKEN_PIPE) {
			err = io.EOF
		}
		return int(n), err
	}
	return int(n), nil
}

func (p *conPTY) Write(data []byte) (int, error) {
	p.inMu.Lock()
	defer p.inMu.Unlock()
	written := 0
	for written < len(data) {
		if p.released.Load() {
			return written, ErrClosed
		}
		var n uint32
		if err := windows.WriteFile(p.in, data[written:], &n, nil); err != nil {
			return written, err
		}
		written += int(n)
	}
	return written, nil
}

func (p *conPTY) Resize(cols, rows int) error {
	p.consoleMu.Lock()
	defer p.consoleMu.Unlock()
	if p.consoleClosed {
		return ErrClosed
	}
	if err := windows.ResizePseudoConsole(p.console, consoleSize(cols, rows)); err != nil {
		return fmt.Errorf("ptyterm: resize pseudo console: %w", err)
	}
	return nil
}

// Wait returns when the shell has exited. The console outlives its shell and
// keeps the output pipe open, so it is closed here for Read to end.
func (p *conPTY) Wait() error {
	_, err := windows.WaitForSingleObject(p.process, windows.INFINITE)
	p.exited.Store(true)
	p.closeConsole()
	return err
}

// closeConsole closes the console, which ends the programs attached to it.
// Before Windows 11 24H2 the call blocks until they are gone and the output
// has been read, so it runs in a goroutine of its own, which ends then.
func (p *conPTY) closeConsole() {
	p.consoleMu.Lock()
	defer p.consoleMu.Unlock()
	if p.consoleClosed {
		return
	}
	p.consoleClosed = true
	go windows.ClosePseudoConsole(p.console)
}

func (p *conPTY) hangup(bool) error {
	p.closeConsole()
	return nil
}

func (p *conPTY) terminate() {
	if !p.exited.Load() {
		_ = proctree.KillPID(p.pid)
	}
}

func (p *conPTY) kill() {
	if !p.exited.Load() {
		_ = windows.TerminateProcess(p.process, 1)
	}
}

// release closes the handles. A call still blocked on a pipe is canceled
// first; one that will not return keeps its handle rather than have it
// closed, and perhaps reused, under it.
func (p *conPTY) release() {
	if p.released.Swap(true) {
		return
	}
	closePipe(&p.inMu, p.in)
	closePipe(&p.outMu, p.out)
	if p.exited.Load() {
		_ = windows.CloseHandle(p.process)
	}
}

func closePipe(mu *sync.Mutex, h windows.Handle) {
	for range 100 {
		if mu.TryLock() {
			_ = windows.CloseHandle(h)
			mu.Unlock()
			return
		}
		_ = windows.CancelIoEx(h, nil)
		time.Sleep(10 * time.Millisecond)
	}
}

// resolveShell is the shell's command line: PowerShell 7, Windows
// PowerShell, or the command prompt.
func resolveShell() []string {
	for _, name := range []string{"pwsh.exe", "powershell.exe"} {
		if path, err := exec.LookPath(name); err == nil {
			return []string{path, "-NoLogo"}
		}
	}
	if path := strings.TrimSpace(os.Getenv("COMSPEC")); path != "" {
		if fi, err := os.Stat(path); err == nil && !fi.IsDir() {
			return []string{path}
		}
	}
	if path, err := exec.LookPath("cmd.exe"); err == nil {
		return []string{path}
	}
	return []string{`C:\Windows\System32\cmd.exe`}
}

// environmentBlock encodes env for CreateProcess: sorted, each entry ended by
// a NUL and the whole by another. The last of a repeated name wins, as in
// os/exec, and names that differ only in case are one.
func environmentBlock(env []string) ([]uint16, error) {
	byName := make(map[string]string, len(env))
	for _, kv := range env {
		if strings.IndexByte(kv, 0) >= 0 {
			return nil, errors.New("ptyterm: NUL in environment")
		}
		// A leading "=" is part of the name ("=C:=C:\dir").
		i := strings.IndexByte(strings.TrimPrefix(kv, "="), '=')
		if i < 0 {
			continue
		}
		name := kv[:i+len(kv)-len(strings.TrimPrefix(kv, "="))]
		byName[strings.ToUpper(name)] = kv
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	slices.Sort(names)
	var block []uint16
	for _, name := range names {
		block = append(block, utf16.Encode([]rune(byName[name]))...)
		block = append(block, 0)
	}
	if len(block) == 0 {
		block = append(block, 0)
	}
	return append(block, 0), nil
}
