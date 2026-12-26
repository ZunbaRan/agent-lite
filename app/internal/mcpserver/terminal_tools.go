package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"agentlite/internal/imbridge"
)

// The shared terminal: the agent runs commands in the Workbench drawer's
// terminal, where the user sees them run and can type too.

const (
	terminalDefaultTimeout = 120 * time.Second
	// terminalMaxTimeout stays under the 300s the MCP mounts give a tool
	// call, so a slow command comes back as timed out, not as a lost call.
	terminalMaxTimeout = 240 * time.Second
	// terminalOutputBudget bounds what a call returns to the model, in
	// bytes; the end of the output, where errors are, gets most of it.
	terminalOutputBudget = 24_000
	terminalDefaultLines = 200
	terminalMaxLines     = 2000
)

// TerminalExecRequest is a command for the shared terminal. SessionID and
// WorkDir come from the host's Invocation, never from tool arguments.
type TerminalExecRequest struct {
	SessionID string
	WorkDir   string
	Command   string
	Timeout   time.Duration
}

// TerminalExecResult is what a command printed and how it ended.
type TerminalExecResult struct {
	Output string `json:"output"`
	// ExitCode is -1 when the command's exit code is not known, as when
	// it timed out.
	ExitCode int `json:"exit_code"`
	// TimedOut tells that the command still runs in the terminal.
	TimedOut bool `json:"timed_out,omitempty"`
	// Truncated tells that Output lacks its beginning or its middle.
	Truncated bool   `json:"truncated,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
}

// TerminalReadRequest asks for what the shared terminal shows.
type TerminalReadRequest struct {
	SessionID string
	MaxLines  int
}

// TerminalScreen is what the shared terminal shows.
type TerminalScreen struct {
	Text    string `json:"text"`
	Cwd     string `json:"cwd,omitempty"`
	Running bool   `json:"running"`
	// Busy tells that a terminal_exec command still has the terminal.
	Busy      bool `json:"busy,omitempty"`
	Truncated bool `json:"truncated,omitempty"`
}

// TerminalExecutor runs commands in the user's shared terminal and reads
// it. The shell implements it over internal/termhost; mcpserver stays free
// of windows and pseudo-terminals. Its methods run on MCP goroutines.
type TerminalExecutor interface {
	TerminalExec(ctx context.Context, req TerminalExecRequest) (TerminalExecResult, error)
	TerminalRead(ctx context.Context, req TerminalReadRequest) (TerminalScreen, error)
}

type terminalExecInput struct {
	Command        string `json:"command" jsonschema:"shell command line to run in the user's shared terminal; it runs in the terminal's own shell, so cd and exports persist"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"optional seconds to wait for the command (default 120, max 240); a command that takes longer keeps running in the terminal"`
}

type terminalReadInput struct {
	MaxLines int `json:"max_lines,omitempty" jsonschema:"optional number of lines to read from the end of the terminal (default 200, max 2000)"`
}

// RegisterTerminalTools registers terminal_exec and terminal_read over exec.
// Call it once, before serving. Like the desktop tools, they are foreground
// studio tools: never on the lean core server, never given to background
// workers, and refused for turns that come from a remote IM or A2A channel.
func (s *Server) RegisterTerminalTools(exec TerminalExecutor) {
	if exec == nil {
		return
	}
	addStudioUI(s, "terminal_exec", "Run a shell command visibly in the user's shared sidebar terminal and return its output and exit code. The user sees the command run and shares the shell: its working directory, environment and history persist between calls. One command at a time per terminal; a command still running after the timeout keeps running (use terminal_read to check on it).", func(ctx context.Context, in terminalExecInput) (*Result, any, error) {
		return s.terminalExec(ctx, exec, in)
	})
	addStudioUI(s, "terminal_read", "Read what the user's shared sidebar terminal shows: its recent scrollback, working directory, and whether its shell is running or busy with a command.", func(ctx context.Context, in terminalReadInput) (*Result, any, error) {
		return s.terminalRead(ctx, exec, in)
	})
}

// guardTerminal refuses callers that must not reach the user's terminal:
// background workers and turns that came in over a remote channel. It
// returns the trusted invocation of the caller otherwise.
func (s *Server) guardTerminal(ctx context.Context) (Invocation, string) {
	const what = "cannot use the user's shared terminal"
	if isBGWorker(ctx) {
		return Invocation{}, "background workers " + what
	}
	if ch, ok := imbridge.RemoteOrigin(ctx); ok {
		return Invocation{}, fmt.Sprintf("remote IM channel (%s) %s", ch, what)
	}
	raw, explicit := InvocationFromContext(ctx)
	for _, inv := range []Invocation{raw, s.invocation(ctx)} {
		if strings.TrimSpace(inv.RemoteOrigin) != "" {
			return Invocation{}, fmt.Sprintf("remote channel (%s) %s", inv.RemoteOrigin, what)
		}
		if isRemoteIMPrincipal(inv.Principal) {
			return Invocation{}, fmt.Sprintf("remote principal (%s) %s", inv.Principal, what)
		}
	}
	resolved := s.invocation(ctx)
	if explicit && strings.TrimSpace(resolved.SessionID) == "" {
		resolved = raw
	}
	return resolved, ""
}

func (s *Server) terminalExec(ctx context.Context, exec TerminalExecutor, in terminalExecInput) (*Result, any, error) {
	inv, errMsg := s.guardTerminal(ctx)
	if errMsg != "" {
		return fail("%s", errMsg)
	}
	if strings.TrimSpace(in.Command) == "" {
		return fail("command is required")
	}
	timeout := terminalDefaultTimeout
	if in.TimeoutSeconds > 0 {
		timeout = min(time.Duration(in.TimeoutSeconds)*time.Second, terminalMaxTimeout)
	}
	res, err := exec.TerminalExec(ctx, TerminalExecRequest{
		SessionID: inv.SessionID,
		WorkDir:   inv.WorkDir,
		Command:   in.Command,
		Timeout:   timeout,
	})
	if err != nil {
		if out := strings.TrimSpace(res.Output); out != "" {
			clipped, _ := clipTerminalText(out, terminalOutputBudget)
			return fail("terminal_exec failed: %v\n--- output so far ---\n%s", err, clipped)
		}
		return fail("terminal_exec failed: %v", err)
	}
	var clipped bool
	res.Output, clipped = clipTerminalText(res.Output, terminalOutputBudget)
	res.Truncated = res.Truncated || clipped

	var b strings.Builder
	if res.TimedOut {
		fmt.Fprintf(&b, "timed out after %s: the command is still running in the terminal; use terminal_read to check on it\n", timeout)
	} else {
		fmt.Fprintf(&b, "exit_code: %d\n", res.ExitCode)
	}
	if res.Cwd != "" {
		fmt.Fprintf(&b, "cwd: %s\n", res.Cwd)
	}
	if res.Truncated {
		b.WriteString("output: truncated\n")
	}
	b.WriteString("--- output ---\n")
	b.WriteString(res.Output)
	return textResult(b.String(), res)
}

func (s *Server) terminalRead(ctx context.Context, exec TerminalExecutor, in terminalReadInput) (*Result, any, error) {
	inv, errMsg := s.guardTerminal(ctx)
	if errMsg != "" {
		return fail("%s", errMsg)
	}
	lines := in.MaxLines
	if lines <= 0 {
		lines = terminalDefaultLines
	}
	lines = min(lines, terminalMaxLines)
	scr, err := exec.TerminalRead(ctx, TerminalReadRequest{SessionID: inv.SessionID, MaxLines: lines})
	if err != nil {
		return fail("terminal_read failed: %v", err)
	}
	var clipped bool
	scr.Text, clipped = clipTerminalText(scr.Text, terminalOutputBudget)
	scr.Truncated = scr.Truncated || clipped

	var b strings.Builder
	fmt.Fprintf(&b, "running: %t\n", scr.Running)
	if scr.Busy {
		b.WriteString("busy: a terminal_exec command is still running\n")
	}
	if scr.Cwd != "" {
		fmt.Fprintf(&b, "cwd: %s\n", scr.Cwd)
	}
	if scr.Truncated {
		b.WriteString("screen: truncated\n")
	}
	b.WriteString("--- terminal ---\n")
	b.WriteString(scr.Text)
	return textResult(b.String(), scr)
}

// clipTerminalText keeps text within limit bytes: a quarter from its start
// and the rest from its end, cut between characters, with a note of what
// was left out. It reports whether it cut.
func clipTerminalText(text string, limit int) (string, bool) {
	if limit <= 0 || len(text) <= limit {
		return text, false
	}
	head := limit / 4
	for head > 0 && !utf8.RuneStart(text[head]) {
		head--
	}
	tail := len(text) - (limit - limit/4)
	for tail < len(text) && !utf8.RuneStart(text[tail]) {
		tail++
	}
	return fmt.Sprintf("%s\n[... %d bytes omitted ...]\n%s", text[:head], tail-head, text[tail:]), true
}
