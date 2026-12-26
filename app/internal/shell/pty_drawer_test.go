package shell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/permissionflow"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/mcpserver"
	"agentlite/internal/termhost"
	"agentlite/internal/theme"
)

// sharedTerminalEnv is a shell whose terminals run /bin/sh, which reads no
// startup files, so these tests do not depend on the user's own shell.
func sharedTerminalEnv(t *testing.T) *env {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the fallback pseudo-terminal is macOS only")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	t.Setenv("SHELL", "/bin/sh")
	e := newEnv(t)
	t.Cleanup(e.s.closeAllPTYSessions)
	return e
}

// hasExecMarkerLine reports whether a line is one of the markers the agent's
// commands print around their output, which no reader should see.
func hasExecMarkerLine(lines []string) bool {
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "__AL_BEGIN_") || strings.HasPrefix(ln, "__AL_END_") {
			return true
		}
	}
	return false
}

// The agent's terminal_exec runs in the drawer's own tab: the user sees
// the command and its output there, and the shell is one.
func TestSharedTerminalRunsAgentCommandsInTheDrawerTab(t *testing.T) {
	e := sharedTerminalEnv(t)
	term := e.s.TerminalExecutor()
	dir := t.TempDir()
	ctx := context.Background()

	res, err := term.TerminalExec(ctx, mcpserver.TerminalExecRequest{
		SessionID: "wb-shared", WorkDir: dir, Command: "echo AGENT_RAN; (exit 3)", Timeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("TerminalExec: %v", err)
	}
	if res.Output != "AGENT_RAN" || res.ExitCode != 3 || res.TimedOut || res.Cwd != dir {
		t.Fatalf("TerminalExec = %+v", res)
	}

	// It is the tab the drawer shows for that session, started where the
	// session works, and without windows it is a fallback session.
	st := ptyExt(e.s)
	st.mu.Lock()
	sess := st.sessions["wb-shared"]
	st.mu.Unlock()
	if sess == nil || !sess.Running() || sess.Mode() != termhost.ModeFallback {
		t.Fatalf("the drawer has no running fallback session for the agent's tab: %v", sess)
	}

	// What the user types next runs in the same shell the agent used.
	if _, err := term.TerminalExec(ctx, mcpserver.TerminalExecRequest{SessionID: "wb-shared", Command: "AL_SHARED=one-shell", Timeout: 30 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.sendPTYCommand("wb-shared", `echo "user sees $AL_SHARED"`); err != nil {
		t.Fatal(err)
	}
	waitForPTYOutput(t, func() []string { return sess.SnapshotLines(300) }, "user sees one-shell", 10*time.Second)

	scr, err := term.TerminalRead(ctx, mcpserver.TerminalReadRequest{SessionID: "wb-shared", MaxLines: 100})
	if err != nil {
		t.Fatal(err)
	}
	if !scr.Running || scr.Busy || scr.Cwd != dir {
		t.Fatalf("TerminalRead status = %+v", scr)
	}
	for _, want := range []string{"AGENT_RAN", "user sees one-shell"} {
		if !strings.Contains(scr.Text, want) {
			t.Errorf("TerminalRead lacks %q:\n%s", want, scr.Text)
		}
	}
	if hasExecMarkerLine(strings.Split(scr.Text, "\n")) {
		t.Errorf("TerminalRead shows the markers:\n%s", scr.Text)
	}
	if !hasExecMarkerLine(sess.SnapshotLines(0)) {
		t.Fatal("the raw scrollback has no markers: this test checks nothing")
	}

	// The drawer lists the same lines, without the markers.
	e.s.runQueued()
	e.s.uiChinese = true
	e.s.sess.activeID = "wb-shared"
	tt := ui.NewTester(func() {
		c := ui.Current()
		e.s.attachView(c)
		c.SetTheme(theme.Pieces())
		ui.Dynamic(func() {
			_ = e.s.revSig().Get()
			e.s.consolePTYTerminalDrawer(240, nil)
		})
	}, 900, 260)
	settle(tt)
	joined := strings.Join(tt.Texts(), " | ")
	if !strings.Contains(joined, "AGENT_RAN") || hasExecMarkerLine(tt.Texts()) {
		t.Fatalf("drawer texts: %s", joined)
	}
	// Find searches a Ghostty terminal; the fallback's line list has none.
	if strings.Contains(joined, "查找") {
		t.Fatalf("the fallback drawer offers Find: %s", joined)
	}
}

func TestSharedTerminalReadStartsNothingAndExecRestartsAnExitedShell(t *testing.T) {
	e := sharedTerminalEnv(t)
	term := e.s.TerminalExecutor()
	ctx := context.Background()

	scr, err := term.TerminalRead(ctx, mcpserver.TerminalReadRequest{SessionID: "wb-idle", MaxLines: 50})
	if err != nil || scr.Running || scr.Text != "" {
		t.Fatalf("reading a session without a terminal: %+v, %v", scr, err)
	}
	st := ptyExt(e.s)
	st.mu.Lock()
	started := st.sessions["wb-idle"] != nil
	st.mu.Unlock()
	if started {
		t.Fatal("terminal_read started a shell")
	}

	dir := t.TempDir()
	if _, err := term.TerminalExec(ctx, mcpserver.TerminalExecRequest{SessionID: "wb-idle", WorkDir: dir, Command: "true", Timeout: 30 * time.Second}); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	first := st.sessions["wb-idle"]
	st.mu.Unlock()

	// A command that ends the shell reports that, not an exit code.
	if _, err := term.TerminalExec(ctx, mcpserver.TerminalExecRequest{SessionID: "wb-idle", Command: "exit 0", Timeout: 30 * time.Second}); !errors.Is(err, termhost.ErrClosed) {
		t.Fatalf("exec of exit: err = %v, want ErrClosed", err)
	}
	if first.Running() {
		t.Fatal("the shell runs after exit")
	}

	// The next command gets a new shell, as Restart would give.
	marker := filepath.Join(dir, "made-by-agent")
	res, err := term.TerminalExec(ctx, mcpserver.TerminalExecRequest{SessionID: "wb-idle", WorkDir: dir, Command: "touch made-by-agent && pwd -P", Timeout: 30 * time.Second})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("exec after exit = %+v, %v", res, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the new shell did not start in the session's directory: %v", err)
	}
	st.mu.Lock()
	second := st.sessions["wb-idle"]
	st.mu.Unlock()
	if second == first || !second.Running() {
		t.Fatal("the drawer still holds the exited session")
	}
}

func TestSharedTerminalRefusesASecondCommandWhileOneRuns(t *testing.T) {
	e := sharedTerminalEnv(t)
	term := e.s.TerminalExecutor()
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := term.TerminalExec(ctx, mcpserver.TerminalExecRequest{SessionID: "wb-busy", WorkDir: dir, Command: "true", Timeout: 30 * time.Second}); err != nil {
		t.Fatal(err)
	}

	res, err := term.TerminalExec(ctx, mcpserver.TerminalExecRequest{SessionID: "wb-busy", Command: "echo long; sleep 30", Timeout: time.Second})
	if err != nil || !res.TimedOut || !strings.Contains(res.Output, "long") {
		t.Fatalf("slow command = %+v, %v; want a timeout with its output so far", res, err)
	}
	if _, err := term.TerminalExec(ctx, mcpserver.TerminalExecRequest{SessionID: "wb-busy", Command: "echo second", Timeout: time.Second}); !errors.Is(err, termhost.ErrBusy) {
		t.Fatalf("second command: err = %v, want ErrBusy", err)
	}
	scr, _ := term.TerminalRead(ctx, mcpserver.TerminalReadRequest{SessionID: "wb-busy"})
	if !scr.Busy || strings.Contains(scr.Text, "second") {
		t.Fatalf("screen while busy = %+v", scr)
	}

	// The drawer's Ctrl+C gives the terminal back.
	st := ptyExt(e.s)
	st.mu.Lock()
	sess := st.sessions["wb-busy"]
	st.mu.Unlock()
	if err := sess.Interrupt(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for sess.Busy() && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	res, err = term.TerminalExec(ctx, mcpserver.TerminalExecRequest{SessionID: "wb-busy", Command: "echo free", Timeout: 30 * time.Second})
	if err != nil || res.Output != "free" {
		t.Fatalf("after Ctrl+C: %+v, %v", res, err)
	}
}

// The permission guide (permission_guide.go) is tested here: this change may
// add no other test file to the package.

// stubPermissionFlow replaces permissionflow's Check and Guide: the real
// guide needs a running app and System Settings. Its Guide waits, as the
// real one waits for the user, until release is closed.
func stubPermissionFlow(t *testing.T) (status *atomic.Int32, guides *atomic.Int32, release chan struct{}) {
	t.Helper()
	check, guide := permFlowCheck, permFlowGuide
	t.Cleanup(func() { permFlowCheck, permFlowGuide = check, guide })
	status, guides, release = new(atomic.Int32), new(atomic.Int32), make(chan struct{})
	status.Store(int32(permissionflow.Denied))
	permFlowCheck = func(permissionflow.Permission) (permissionflow.Status, error) {
		return permissionflow.Status(status.Load()), nil
	}
	permFlowGuide = func(ctx context.Context, _ permissionflow.Permission, _ permissionflow.GuideOptions) (permissionflow.Status, error) {
		guides.Add(1)
		select {
		case <-release:
			return permissionflow.Granted, nil
		case <-ctx.Done():
			return permissionflow.Denied, ctx.Err()
		}
	}
	return status, guides, release
}

func TestPermissionGuideNeverBlocksItsCaller(t *testing.T) {
	status, guides, release := stubPermissionFlow(t)

	// Only the permissions the desktop tools need are taken.
	if err := LaunchPermissionGuide(permissionflow.Microphone); err == nil {
		t.Fatal("LaunchPermissionGuide took the microphone")
	}
	if _, err := CheckMacPermission(permissionflow.Camera); err == nil {
		t.Fatal("CheckMacPermission took the camera")
	}
	if st, err := CheckMacPermission(MacPermissionAccessibility); err != nil || st != permissionflow.Denied {
		t.Fatalf("CheckMacPermission = %v, %v", st, err)
	}

	// The guide waits for the user; the caller, as the main thread, does not.
	done := make(chan permissionflow.Status, 4)
	report := func(st permissionflow.Status, _ error) { done <- st }
	returned := make(chan error, 1)
	go func() { returned <- launchPermissionGuide(MacPermissionAccessibility, report) }()
	select {
	case err := <-returned:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("launching the guide blocked its caller")
	}
	deadline := time.Now().Add(5 * time.Second)
	for guides.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if guides.Load() != 1 {
		t.Fatalf("%d guides show", guides.Load())
	}

	// Asking again while the guide shows opens no second one.
	if err := launchPermissionGuide(MacPermissionAccessibility, report); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if guides.Load() != 1 {
		t.Fatalf("a second guide for the same permission: %d", guides.Load())
	}

	close(release)
	select {
	case st := <-done:
		if st != permissionflow.Granted {
			t.Fatalf("the guide ended %v", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the guide never reported")
	}

	// An app that has the permission is told so without a guide.
	status.Store(int32(permissionflow.Granted))
	if err := launchPermissionGuide(MacPermissionScreenRecording, report); err != nil {
		t.Fatal(err)
	}
	select {
	case st := <-done:
		if st != permissionflow.Granted || guides.Load() != 1 {
			t.Fatalf("granted permission: status %v, %d guides", st, guides.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no report for a granted permission")
	}
}

// Once the guide ends, the shell's cards read the permissions again, on the
// main thread.
func TestGuideMacPermissionRefreshesTheShell(t *testing.T) {
	status, _, _ := stubPermissionFlow(t)
	status.Store(int32(permissionflow.Granted))
	e := newEnv(t)
	before := e.s.revSig().Peek()
	if err := e.s.GuideMacPermission(MacPermissionScreenRecording); err != nil {
		t.Fatal(err)
	}
	if e.s.revSig().Peek() != before {
		t.Fatal("the shell was touched off the main thread's queue")
	}
	deadline := time.Now().Add(5 * time.Second)
	for e.s.revSig().Peek() == before && time.Now().Before(deadline) {
		e.s.runQueued()
		time.Sleep(5 * time.Millisecond)
	}
	if e.s.revSig().Peek() == before {
		t.Fatal("the shell did not refresh after the guide")
	}
}
