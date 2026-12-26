package mcpserver

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/imbridge"
	"agentlite/internal/store"
)

type fakeTerminal struct {
	mu     sync.Mutex
	execs  []TerminalExecRequest
	reads  []TerminalReadRequest
	result TerminalExecResult
	screen TerminalScreen
	err    error
}

func (f *fakeTerminal) TerminalExec(_ context.Context, req TerminalExecRequest) (TerminalExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execs = append(f.execs, req)
	return f.result, f.err
}

func (f *fakeTerminal) TerminalRead(_ context.Context, req TerminalReadRequest) (TerminalScreen, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, req)
	return f.screen, f.err
}

func (f *fakeTerminal) calls() (execs, reads int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.execs), len(f.reads)
}

func newTerminalServer(t *testing.T) (*Server, *fakeTerminal) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := apps.Open(st, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	s := New(d, capability.New(), &fakeUI{})
	term := &fakeTerminal{}
	s.RegisterTerminalTools(term)
	return s, term
}

func TestTerminalToolsAreForegroundStudioTools(t *testing.T) {
	s, _ := newTerminalServer(t)
	core, studio, worker := listServerToolNames(t, s.CoreMCP()), listServerToolNames(t, s.StudioMCP()), listServerToolNames(t, s.WorkerMCP())
	for _, name := range []string{"terminal_exec", "terminal_read"} {
		if !studio[name] {
			t.Errorf("StudioMCP lacks %s", name)
		}
		if core[name] {
			t.Errorf("CoreMCP has %s", name)
		}
		if worker[name] {
			t.Errorf("WorkerMCP has %s: background workers must not reach the user's terminal", name)
		}
	}
	// A session's own servers, made after registration, carry them too.
	_, sessStudio, sessWorker := s.SessionServersForKind("sess-A", "workbench")
	if !listServerToolNames(t, sessStudio)["terminal_exec"] {
		t.Error("a workbench session's studio server lacks terminal_exec")
	}
	if sessWorker != nil && listServerToolNames(t, sessWorker)["terminal_exec"] {
		t.Error("a workbench session's worker server has terminal_exec")
	}

	// Without an executor nothing is registered.
	st, _ := store.Open(filepath.Join(t.TempDir(), "data"))
	d, err := apps.Open(st, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	bare := New(d, capability.New(), &fakeUI{})
	bare.RegisterTerminalTools(nil)
	if listServerToolNames(t, bare.StudioMCP())["terminal_exec"] {
		t.Error("terminal_exec registered without an executor")
	}
}

func TestTerminalExecRunsTheCommandForTheCallingSession(t *testing.T) {
	s, term := newTerminalServer(t)
	term.result = TerminalExecResult{Output: "ok\nbuilt", ExitCode: 2, Cwd: "/work/repo"}
	cs := scopedClient(t, s.StudioMCP(), Invocation{SessionID: "sess-A", WorkDir: "/work/repo"})

	text, isErr := call(t, cs, "terminal_exec", map[string]any{"command": "make build", "timeout_seconds": 30})
	if isErr {
		t.Fatalf("terminal_exec failed: %s", text)
	}
	// A command that fails is a result the model reads, not a tool error.
	for _, want := range []string{"exit_code: 2", "cwd: /work/repo", "ok\nbuilt"} {
		if !strings.Contains(text, want) {
			t.Errorf("result lacks %q:\n%s", want, text)
		}
	}
	if len(term.execs) != 1 {
		t.Fatalf("executor ran %d commands", len(term.execs))
	}
	got := term.execs[0]
	if got.Command != "make build" || got.SessionID != "sess-A" || got.WorkDir != "/work/repo" || got.Timeout != 30*time.Second {
		t.Fatalf("executor got %+v", got)
	}

	// The timeout defaults to two minutes and stays under the MCP call's own.
	call(t, cs, "terminal_exec", map[string]any{"command": "true"})
	call(t, cs, "terminal_exec", map[string]any{"command": "true", "timeout_seconds": 100000})
	if d := term.execs[1].Timeout; d != 120*time.Second {
		t.Errorf("default timeout = %s", d)
	}
	if d := term.execs[2].Timeout; d != terminalMaxTimeout || d >= 300*time.Second {
		t.Errorf("capped timeout = %s", d)
	}

	// An empty command never reaches the terminal.
	if _, isErr := call(t, cs, "terminal_exec", map[string]any{"command": "  "}); !isErr || len(term.execs) != 3 {
		t.Fatalf("empty command: isErr=%v execs=%d", isErr, len(term.execs))
	}
}

func TestTerminalExecReportsTimeoutBusyAndLongOutput(t *testing.T) {
	s, term := newTerminalServer(t)
	cs := scopedClient(t, s.StudioMCP(), Invocation{SessionID: "sess-A"})

	term.result = TerminalExecResult{Output: "compiling", ExitCode: -1, TimedOut: true}
	text, isErr := call(t, cs, "terminal_exec", map[string]any{"command": "sleep 900"})
	if isErr || !strings.Contains(text, "timed out") || !strings.Contains(text, "terminal_read") || strings.Contains(text, "exit_code") {
		t.Fatalf("timed out result: isErr=%v\n%s", isErr, text)
	}

	term.err = errors.New("terminal tab is busy")
	term.result = TerminalExecResult{Output: "partial"}
	text, isErr = call(t, cs, "terminal_exec", map[string]any{"command": "ls"})
	if !isErr || !strings.Contains(text, "busy") || !strings.Contains(text, "partial") {
		t.Fatalf("busy terminal: isErr=%v\n%s", isErr, text)
	}

	// Long output keeps its start and, mostly, its end, within the budget.
	term.err = nil
	term.result = TerminalExecResult{Output: "HEAD-LINE\n" + strings.Repeat("中文 filler line\n", 6000) + "TAIL-ERROR", ExitCode: 1}
	text, isErr = call(t, cs, "terminal_exec", map[string]any{"command": "make"})
	if isErr || !strings.Contains(text, "HEAD-LINE") || !strings.Contains(text, "TAIL-ERROR") || !strings.Contains(text, "omitted") || !strings.Contains(text, "truncated") {
		t.Fatalf("long output lost an end or its note (len %d)", len(text))
	}
	if len(text) > terminalOutputBudget+400 || !utf8.ValidString(text) {
		t.Fatalf("long output: %d bytes, valid UTF-8 %v", len(text), utf8.ValidString(text))
	}
}

func TestTerminalReadReturnsScreenCwdAndStatus(t *testing.T) {
	s, term := newTerminalServer(t)
	term.screen = TerminalScreen{Text: "$ ls\nREADME.md", Cwd: "/work/repo", Running: true, Busy: true}
	cs := scopedClient(t, s.StudioMCP(), Invocation{SessionID: "sess-B"})

	text, isErr := call(t, cs, "terminal_read", map[string]any{})
	if isErr {
		t.Fatalf("terminal_read failed: %s", text)
	}
	for _, want := range []string{"running: true", "busy", "cwd: /work/repo", "README.md"} {
		if !strings.Contains(text, want) {
			t.Errorf("screen lacks %q:\n%s", want, text)
		}
	}
	call(t, cs, "terminal_read", map[string]any{"max_lines": 999999})
	if term.reads[0].SessionID != "sess-B" || term.reads[0].MaxLines != terminalDefaultLines || term.reads[1].MaxLines != terminalMaxLines {
		t.Fatalf("reads = %+v", term.reads)
	}
}

func TestTerminalToolsRefuseRemoteAndBackgroundCallers(t *testing.T) {
	s, term := newTerminalServer(t)
	term.result = TerminalExecResult{Output: "secret"}
	term.screen = TerminalScreen{Text: "secret", Running: true}

	blocked := func(ctx context.Context, name string) {
		t.Helper()
		if res, _, _ := s.terminalExec(ctx, term, terminalExecInput{Command: "id"}); res == nil || !res.IsError {
			t.Errorf("%s: terminal_exec ran", name)
		}
		if res, _, _ := s.terminalRead(ctx, term, terminalReadInput{}); res == nil || !res.IsError {
			t.Errorf("%s: terminal_read ran", name)
		}
	}
	blocked(withBGWorker(context.Background()), "background worker")
	for _, ch := range []string{"feishu", "telegram"} {
		blocked(imbridge.WithRemoteOrigin(context.Background(), ch), "im bridge "+ch)
	}
	blocked(WithInvocation(context.Background(), Invocation{SessionID: "sess-A", RemoteOrigin: "telegram"}), "remote origin")
	blocked(WithInvocation(context.Background(), Invocation{SessionID: "sess-A", Principal: "a2a:peer-7"}), "a2a principal")

	// The same holds through the server, whatever the session.
	for _, inv := range []Invocation{
		{SessionID: "sess-A", Principal: "feishu", RemoteOrigin: "feishu"},
		{SessionID: "sess-A", Principal: "a2a"},
		{SessionID: "sess-A", RemoteOrigin: "a2a"},
	} {
		cs := scopedClient(t, s.StudioMCP(), inv)
		for tool, args := range map[string]map[string]any{"terminal_exec": {"command": "id"}, "terminal_read": {}} {
			text, isErr := call(t, cs, tool, args)
			if !isErr || !strings.Contains(strings.ToLower(text), "remote") || strings.Contains(text, "secret") {
				t.Errorf("%s from %+v: isErr=%v text=%q", tool, inv, isErr, text)
			}
		}
	}

	// A resolver that names a remote origin is honored as well.
	s.SetInvocationResolver(func(context.Context) Invocation {
		return Invocation{SessionID: "sess-A", RemoteOrigin: "lark"}
	})
	blocked(context.Background(), "resolved remote origin")

	if execs, reads := term.calls(); execs != 0 || reads != 0 {
		t.Fatalf("refused callers reached the terminal: %d execs, %d reads", execs, reads)
	}
}
