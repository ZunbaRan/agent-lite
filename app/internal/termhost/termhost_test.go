package termhost

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// newFallbackHost returns a host of ptyterm sessions running /bin/sh, which
// reads no startup files, so the tests do not depend on the user's shell.
func newFallbackHost(t *testing.T, opts Options) *Host {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	t.Setenv("SHELL", "/bin/sh")
	opts.ForceFallback = true
	h := New(opts)
	t.Cleanup(h.CloseAll)
	return h
}

// ensure starts the tab's shell and waits until it runs commands, so that
// what a test types next is not ahead of the shell.
func ensure(t *testing.T, h *Host, tab string) *Session {
	t.Helper()
	s, err := h.Ensure(tab, t.TempDir())
	if err != nil {
		t.Skipf("no pseudo-terminal on this machine: %v", err)
	}
	if res, err := s.Exec(context.Background(), "true", 30*time.Second); err != nil || res.ExitCode != 0 {
		t.Fatalf("the shell does not run commands: %+v, %v", res, err)
	}
	return s
}

// hasMarkerLine reports whether lines hold a marker line of Exec.
func hasMarkerLine(lines []string) bool {
	for _, ln := range lines {
		if markerLineRe.MatchString(strings.TrimSpace(ln)) {
			return true
		}
	}
	return false
}

func hasLine(lines []string, want string) bool {
	for _, ln := range lines {
		if strings.TrimSpace(ln) == want {
			return true
		}
	}
	return false
}

func TestParseExec(t *testing.T) {
	const id = "0123456789ab"
	begin, end := markerHead+markerBegin+id, markerHead+markerEnd+id
	cases := []struct {
		name      string
		lines     []string
		out       []string
		code      int
		started   bool
		finished  bool
		truncated bool
	}{
		{"nothing yet", []string{"$ echo typed"}, nil, -1, false, false, false},
		{"running", []string{"$ typed", begin, "one", "two"}, []string{"one", "two"}, -1, true, false, false},
		{"finished", []string{"$ typed", begin, "one", "", end + ":0", "$"}, []string{"one"}, 0, true, true, false},
		{"exit code", []string{begin, "", end + ":127"}, []string{}, 127, true, true, false},
		{"output ends with an empty line of its own", []string{begin, "a", "", "", end + ":3"}, []string{"a", ""}, 3, true, true, false},
		{"start scrolled out", []string{"late", "", end + ":1", "$"}, []string{"late"}, 1, true, true, true},
		{"another command's markers are not ours", []string{markerHead + markerBegin + "ffffffffffff", "x", "", markerHead + markerEnd + "ffffffffffff:0"}, nil, -1, false, false, false},
		{"end marker text in the output is not the end", []string{begin, end + ":oops", "", end + ":2"}, []string{end + ":oops"}, 2, true, true, false},
	}
	for _, tc := range cases {
		out, code, started, finished, truncated := parseExec(tc.lines, id)
		if len(out) == 0 && len(tc.out) == 0 {
			out, tc.out = nil, nil
		}
		if !reflect.DeepEqual(out, tc.out) || code != tc.code || started != tc.started || finished != tc.finished || truncated != tc.truncated {
			t.Errorf("%s: got out=%q code=%d started=%v finished=%v truncated=%v", tc.name, out, code, started, finished, truncated)
		}
	}
}

// The echo of the typed line must never look like a marker, or Exec would
// take the echo for the command's start or end.
func TestWrapCommandEchoHoldsNoMarker(t *testing.T) {
	const id = "0123456789ab"
	for _, shell := range []string{"zsh", "bash", "sh", "fish", "pwsh", "powershell", "cmd"} {
		line := wrapCommand(shell, "echo 'it''s'; ls", id)
		if strings.Contains(line, markerHead+markerBegin) || strings.Contains(line, markerHead+markerEnd) {
			t.Errorf("%s: typed line holds a whole marker: %s", shell, line)
		}
		if _, _, started, _, _ := parseExec([]string{"prompt% " + line}, id); started {
			t.Errorf("%s: the echo of the typed line parses as a started command", shell)
		}
		if strings.ContainsAny(line, "\r\n") {
			t.Errorf("%s: a one-line command typed as several lines: %q", shell, line)
		}
	}
	// Multi-line commands on Windows shells must also fold onto a single typed line.
	for _, shell := range []string{"pwsh", "powershell", "cmd"} {
		line := wrapCommand(shell, "cd C:\\temp\r\necho 'hi'", id)
		if strings.ContainsAny(line, "\r\n") {
			t.Errorf("%s: multi-line command was not folded onto one typed line: %q", shell, line)
		}
	}
}

func TestStripMarkersShowsTheCommand(t *testing.T) {
	const id = "0123456789ab"
	lines := []string{
		"host% " + strings.TrimPrefix(wrapCommand("zsh", "echo 'a b'", id), " "),
		markerHead + markerBegin + id,
		"a b",
		"",
		markerHead + markerEnd + id + ":0",
		"host%",
	}
	got := stripMarkers(lines)
	want := []string{"host% echo 'a b'", "a b", "host%"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stripMarkers(zsh) = %q, want %q", got, want)
	}

	psLines := []string{
		"PS C:\\work> " + strings.TrimPrefix(wrapCommand("pwsh", "Write-Output 'a b'", id), " "),
		markerHead + markerBegin + id,
		"a b",
		"",
		markerHead + markerEnd + id + ":0",
		"PS C:\\work>",
	}
	if gotPS := stripMarkers(psLines); !reflect.DeepEqual(gotPS, []string{"PS C:\\work> Write-Output 'a b'", "a b", "PS C:\\work>"}) {
		t.Fatalf("stripMarkers(pwsh) = %q", gotPS)
	}

	cmdLines := []string{
		"C:\\work>" + wrapCommand("cmd", "echo a b", id),
		markerHead + markerBegin + id,
		"a b",
		"",
		markerHead + markerEnd + id + ":0",
		"C:\\work>",
	}
	if gotCmd := stripMarkers(cmdLines); !reflect.DeepEqual(gotCmd, []string{"C:\\work>echo a b", "a b", "C:\\work>"}) {
		t.Fatalf("stripMarkers(cmd) = %q", gotCmd)
	}
}

func TestExecWindowsConPTY(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows ConPTY test")
	}
	dir := t.TempDir()
	h := New(Options{ForceFallback: true, Cols: 120, Rows: 30})
	t.Cleanup(h.CloseAll)
	s, err := h.Ensure("win", dir)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if s.shell != "pwsh" && s.shell != "powershell" {
		t.Skipf("PowerShell not default shell (%s)", s.shell)
	}
	res, err := h.Exec(context.Background(), "win", "Write-Output 'hello-win'; cmd /c exit 7", 30*time.Second)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if strings.TrimSpace(res.Output) != "hello-win" || res.ExitCode != 7 {
		t.Fatalf("Exec = %+v, want hello-win & exit 7", res)
	}
	res, err = h.Exec(context.Background(), "win", "$env:AL_WIN_KEPT='yes'\nWrite-Output $env:AL_WIN_KEPT", 30*time.Second)
	if err != nil || strings.TrimSpace(res.Output) != "yes" || res.ExitCode != 0 {
		t.Fatalf("multi-line PowerShell Exec = %+v, %v", res, err)
	}
	if screen, err := h.ReadScreen("win", 0); err != nil || hasMarkerLine(screen) {
		t.Fatalf("ReadScreen on Windows leaked markers: err=%v\n%s", err, strings.Join(screen, "\n"))
	}
}

func TestExecReturnsOutputAndExitCode(t *testing.T) {
	h := newFallbackHost(t, Options{})
	s := ensure(t, h, "tab")
	if s.Mode() != ModeFallback || s.Terminal() != nil {
		t.Fatalf("forced fallback gave mode %v", s.Mode())
	}

	res, err := h.Exec(context.Background(), "tab", "echo hello; echo 'it'\\''s'; (exit 7)", 20*time.Second)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if res.Output != "hello\nit's" || res.ExitCode != 7 || res.TimedOut {
		t.Fatalf("Exec = %+v", res)
	}

	// Several lines run as one command, and the shell keeps its state.
	dir := t.TempDir()
	res, err = h.Exec(context.Background(), "tab", "cd "+shellQuote(dir)+"\nexport AL_T=kept\npwd -P", 20*time.Second)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("multi-line Exec = %+v, %v", res, err)
	}
	real, _ := filepath.EvalSymlinks(dir)
	if res.Output != real {
		t.Fatalf("pwd printed %q, want %q", res.Output, real)
	}
	res, err = h.Exec(context.Background(), "tab", `printf '%s' "$AL_T"`, 20*time.Second)
	if err != nil || res.Output != "kept" || res.ExitCode != 0 {
		t.Fatalf("the shell lost its state: %+v, %v", res, err)
	}

	// Neither the markers nor the wrapper reach a reader of the screen.
	screen, err := h.ReadScreen("tab", 0)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(screen, "\n")
	if hasMarkerLine(screen) {
		t.Fatalf("ReadScreen shows markers:\n%s", joined)
	}
	if !hasMarkerLine(s.SnapshotLines(0)) {
		t.Fatal("the raw scrollback has no markers: this test checks nothing")
	}
	if !strings.Contains(joined, "hello") || !strings.Contains(joined, "kept") {
		t.Fatalf("ReadScreen lost the output:\n%s", joined)
	}
	if last, _ := h.ReadScreen("tab", 2); len(last) > 2 {
		t.Fatalf("ReadScreen(2) returned %d lines", len(last))
	}
}

func TestExecRefusesWhileBusyAndInterruptEndsIt(t *testing.T) {
	h := newFallbackHost(t, Options{})
	s := ensure(t, h, "tab")

	type outcome struct {
		res ExecResult
		err error
	}
	first := make(chan outcome, 1)
	go func() {
		res, err := h.Exec(context.Background(), "tab", "echo started; sleep 30", 60*time.Second)
		first <- outcome{res, err}
	}()
	// The line "started" is the command's output; the echo of what was
	// typed holds more than that.
	waitFor(t, 10*time.Second, "the first command to start", func() bool { return hasLine(s.SnapshotLines(0), "started") })
	time.Sleep(300 * time.Millisecond) // sleep is in the foreground by now

	if _, err := h.Exec(context.Background(), "tab", "echo second", 5*time.Second); !errors.Is(err, ErrBusy) {
		t.Fatalf("Exec during another Exec: err = %v, want ErrBusy", err)
	}
	if strings.Contains(strings.Join(s.SnapshotLines(0), "\n"), "second") {
		t.Fatal("a refused Exec typed its command")
	}

	if err := h.Interrupt("tab"); err != nil {
		t.Fatal(err)
	}
	select {
	case o := <-first:
		if o.err != nil || o.res.ExitCode != 130 || !strings.Contains(o.res.Output, "started") {
			t.Fatalf("interrupted Exec = %+v, %v; want exit code 130", o.res, o.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Interrupt did not end the Exec")
	}

	res, err := h.Exec(context.Background(), "tab", "echo free", 20*time.Second)
	if err != nil || res.Output != "free" || res.ExitCode != 0 {
		t.Fatalf("Exec after the interrupt = %+v, %v", res, err)
	}
}

func TestExecTimeoutKeepsTheTabBusyUntilTheCommandEnds(t *testing.T) {
	h := newFallbackHost(t, Options{})
	s := ensure(t, h, "tab")

	res, err := h.Exec(context.Background(), "tab", "echo slow; sleep 3; echo done", time.Second)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if !res.TimedOut || res.ExitCode != -1 || !strings.Contains(res.Output, "slow") || strings.Contains(res.Output, "done") {
		t.Fatalf("timed out Exec = %+v", res)
	}
	if !s.Busy() {
		t.Fatal("the tab is free while the timed out command runs")
	}
	if _, err := h.Exec(context.Background(), "tab", "echo early", time.Second); !errors.Is(err, ErrBusy) {
		t.Fatalf("Exec while the timed out command runs: err = %v, want ErrBusy", err)
	}
	waitFor(t, 15*time.Second, "the tab to be free", func() bool { return !s.Busy() })
	res, err = h.Exec(context.Background(), "tab", "echo after", 20*time.Second)
	if err != nil || res.Output != "after" || res.ExitCode != 0 {
		t.Fatalf("Exec after the command ended = %+v, %v", res, err)
	}
}

func TestExecStopsWaitingWhenTheContextEnds(t *testing.T) {
	h := newFallbackHost(t, Options{})
	ensure(t, h, "tab")
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	_, err := h.Exec(ctx, "tab", "sleep 30", 60*time.Second)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the context's", err)
	}
	time.Sleep(300 * time.Millisecond) // sleep is in the foreground by now
	if err := h.Interrupt("tab"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the tab to be free", func() bool { return !h.Session("tab").Busy() })
}

func TestClearHidesOldLinesOnly(t *testing.T) {
	h := newFallbackHost(t, Options{})
	s := ensure(t, h, "tab")
	if _, err := h.Exec(context.Background(), "tab", "echo before", 20*time.Second); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // the prompt after the command is printed
	if err := h.Clear("tab"); err != nil {
		t.Fatal(err)
	}
	if got := s.VisibleLines(0); len(got) != 0 {
		t.Fatalf("lines after Clear: %q", got)
	}
	if !strings.Contains(strings.Join(s.SnapshotLines(0), "\n"), "before") {
		t.Fatal("Clear dropped the scrollback itself")
	}
	if _, err := h.Exec(context.Background(), "tab", "echo next", 20*time.Second); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(s.ReadScreen(0), "\n")
	if strings.Contains(joined, "before") || !strings.Contains(joined, "next") {
		t.Fatalf("after Clear the screen reads:\n%s", joined)
	}
}

func TestSessionsDirExitAndClose(t *testing.T) {
	var exits, updates atomic.Int32
	h := newFallbackHost(t, Options{
		OnExit:   func(string, int) { exits.Add(1) },
		OnUpdate: func(string) { updates.Add(1) },
	})
	dir := t.TempDir()
	a, err := h.Ensure("a", dir)
	if err != nil {
		t.Skipf("no pseudo-terminal on this machine: %v", err)
	}
	if again, _ := h.Ensure("a", ""); again != a {
		t.Fatal("Ensure started a second shell for a running tab")
	}
	if h.Dir("a") != dir || !h.Running("a") {
		t.Fatalf("Dir = %q Running = %v", h.Dir("a"), h.Running("a"))
	}
	if h.Running("missing") || h.Dir("missing") != "" {
		t.Fatal("a tab without a session reports one")
	}
	if err := h.SendInput("missing", "x"); !errors.Is(err, ErrNoSession) {
		t.Fatalf("SendInput to a missing tab: %v", err)
	}

	// The shell exits by itself: the host is told, and Exec refuses.
	if err := h.SendInput("a", "exit\r"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the shell to exit", func() bool { return !a.Running() && exits.Load() == 1 })
	if updates.Load() == 0 {
		t.Fatal("no update for output or exit")
	}
	if _, err := a.Exec(context.Background(), "echo x", time.Second); !errors.Is(err, ErrClosed) {
		t.Fatalf("Exec on an exited shell: %v", err)
	}
	if h.Session("a") != a {
		t.Fatal("an exited session is forgotten before anyone restarts it")
	}

	// Restart starts a new shell where the old one was.
	b, err := h.Restart("a", "")
	if err != nil || b == a || !b.Running() || b.Dir() != dir {
		t.Fatalf("Restart: %v, same=%v", err, b == a)
	}
	c := ensure(t, h, "c")
	h.Close("c")
	if c.Running() || h.Session("c") != nil {
		t.Fatal("Close left the tab")
	}
	h.CloseAll()
	if b.Running() || h.Session("a") != nil {
		t.Fatal("CloseAll left a session")
	}
	if exits.Load() != 1 {
		t.Fatalf("closing sessions reported %d exits, want only the shell's own", exits.Load())
	}
}

// With AL_TERMHOST_GHOSTTY=1 and libghostty-vt available, the same Exec
// runs in a Ghostty terminal no view shows.
func TestExecInGhosttyTerminal(t *testing.T) {
	if os.Getenv("AL_TERMHOST_GHOSTTY") == "" {
		t.Skip("set AL_TERMHOST_GHOSTTY=1 to load libghostty-vt")
	}
	if err := GhosttyAvailable(); err != nil {
		t.Skipf("libghostty-vt: %v", err)
	}
	h := New(Options{})
	t.Cleanup(h.CloseAll)
	s, err := h.Ensure("g", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if s.Mode() != ModeGhostty || s.Terminal() == nil {
		t.Fatalf("mode = %v", s.Mode())
	}
	res, err := s.Exec(context.Background(), "echo ghost; (exit 4)", 30*time.Second)
	if err != nil || res.Output != "ghost" || res.ExitCode != 4 {
		t.Fatalf("Exec = %+v, %v", res, err)
	}
	if screen := s.ReadScreen(0); hasMarkerLine(screen) {
		t.Fatalf("ReadScreen shows markers:\n%s", strings.Join(screen, "\n"))
	}
}

func TestAfterClear(t *testing.T) {
	mark := clearMark{set: true, count: 3, prev: "out", last: "$"}
	cases := []struct {
		name string
		all  []string
		want []string
	}{
		{"nothing new", []string{"$ ls", "out", "$"}, nil},
		{"a command typed after the prompt", []string{"$ ls", "out", "$ pwd", "/tmp", "$"}, []string{"$ pwd", "/tmp", "$"}},
		{"the buffer dropped a line", []string{"out", "$ pwd", "/tmp", "$"}, []string{"$ pwd", "/tmp", "$"}},
		{"the marked line is gone", []string{"/tmp", "$ id", "me", "$"}, []string{"/tmp", "$ id", "me", "$"}},
	}
	for _, tc := range cases {
		got := afterClear(tc.all, mark)
		if len(got) == 0 && len(tc.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := afterClear([]string{"a"}, clearMark{}); len(got) != 1 {
		t.Errorf("no mark hides lines: %q", got)
	}
}

func waitFor(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
