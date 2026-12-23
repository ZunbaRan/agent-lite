package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"agentlite/internal/control"
)

// Passwords on the command line. In this order a command takes one from:
//
//	--password-stdin       the first line of standard input
//	--password <pw>        convenient on a test LAN; the shell's history and
//	                       the process list show it
//	AGENT_LITE_PASSWORD    for scripts
//	a hidden prompt        when standard input is a terminal
//
// No command prints or logs a password.

const (
	envPassword        = "AGENT_LITE_PASSWORD"
	envCurrentPassword = "AGENT_LITE_CURRENT_PASSWORD"
)

var errNoTerminal = errors.New("standard input is not a terminal")

// Replaced by tests.
var (
	passwordStdin  io.Reader = os.Stdin
	promptPassword           = promptHidden
)

// passwordReader reads the passwords of one command. Lines of standard input
// are taken in the order the command asks for them.
type passwordReader struct {
	useStdin bool
	in       *bufio.Reader
}

func newPasswordReader(useStdin bool) *passwordReader {
	return &passwordReader{useStdin: useStdin, in: bufio.NewReader(passwordStdin)}
}

// read returns one password: from the flag's value, the environment variable
// env or a prompt. confirm asks for it twice, at a prompt only.
func (p *passwordReader) read(flagValue, env, prompt string, confirm bool) (string, error) {
	if p.useStdin {
		line, err := p.in.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if err != nil && !errors.Is(err, io.EOF) {
				return "", err
			}
			return "", control.ErrInvalidArg("no password on standard input")
		}
		return line, nil
	}
	if flagValue != "" {
		return flagValue, nil
	}
	if v := os.Getenv(env); v != "" {
		return v, nil
	}
	pw, err := promptPassword(prompt + ": ")
	if errors.Is(err, errNoTerminal) {
		return "", control.ErrInvalidArg("a password is required: use --password-stdin, or set " + env)
	}
	if err != nil {
		return "", err
	}
	if pw == "" {
		return "", control.ErrInvalidArg("the password is empty")
	}
	if confirm {
		again, err := promptPassword(prompt + " (again): ")
		if err != nil {
			return "", err
		}
		if again != pw {
			return "", control.ErrInvalidArg("the two passwords differ")
		}
	}
	return pw, nil
}

// promptHidden asks on the terminal and reads a line without echoing it.
func promptHidden(prompt string) (string, error) {
	restore, err := disableEcho(os.Stdin)
	if err != nil {
		return "", errNoTerminal
	}
	// Ctrl+C at the prompt must not leave the terminal without echo.
	interrupted := make(chan os.Signal, 1)
	signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-interrupted:
			restore()
			fmt.Fprintln(os.Stderr)
			os.Exit(130)
		case <-done:
		}
	}()
	defer func() {
		signal.Stop(interrupted)
		close(done)
		restore()
		fmt.Fprintln(os.Stderr) // the Enter that ended the line was not echoed
	}()

	fmt.Fprint(os.Stderr, prompt)
	var line []byte
	buf := make([]byte, 1) // no read-ahead: a second prompt reads the next line
	for {
		n, err := os.Stdin.Read(buf)
		if n == 1 {
			if buf[0] == '\n' {
				break
			}
			line = append(line, buf[0])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return strings.TrimRight(string(line), "\r"), nil
}
