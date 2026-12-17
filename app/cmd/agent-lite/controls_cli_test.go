package main

import (
	"encoding/json"
	"strings"
	"testing"

	"agentlite/internal/control"
	"agentlite/pkg/appkit"
)

func TestCLIHeadlessControlsLifecycleAndCrossProcessUndo(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("AGENT_LITE_FAKE", "1")
	t.Setenv("AGENT_LITE_DATA", dataDir)

	// 1. controls list
	out, errOut, code := runCLI(t, "--headless", "--json", "controls", "list")
	if code != 0 {
		t.Fatalf("controls list failed (%d): %s %s", code, out, errOut)
	}
	var listRes control.ControlsListResponse
	if err := json.Unmarshal([]byte(out), &listRes); err != nil || listRes.Count < 8 {
		t.Fatalf("decode controls list: count=%d err=%v\n%s", listRes.Count, err, out)
	}

	// 2. controls pin & inspect across separate headless CLI invocations (SQLite persistence!)
	out, errOut, code = runCLI(t, "--headless", "--json", "controls", "pin", "surface:control:timers:focus-25")
	if code != 0 || !strings.Contains(out, `"pinned": true`) {
		t.Fatalf("controls pin failed (%d): %s %s", code, out, errOut)
	}
	out, errOut, code = runCLI(t, "--headless", "--json", "controls", "inspect", "surface:control:timers:focus-25")
	if code != 0 {
		t.Fatalf("controls inspect failed (%d): %s %s", code, out, errOut)
	}
	var snap appkit.ControlSnapshot
	if err := json.Unmarshal([]byte(out), &snap); err != nil || !snap.Pinned {
		t.Fatalf("expected Pinned=true persisted across headless CLI process, got %+v (err=%v)", snap, err)
	}

	// 3. controls invoke (start Focus 25 timer) -> verify running=1 -> controls undo -> verify running=0!
	out, errOut, code = runCLI(t, "--headless", "--json", "controls", "invoke", "surface:control:timers:focus-25")
	if code != 0 {
		t.Fatalf("controls invoke focus-25 failed (%d): %s %s", code, out, errOut)
	}
	var invokeRes appkit.ActionResult
	if err := json.Unmarshal([]byte(out), &invokeRes); err != nil || !invokeRes.OK || !invokeRes.CanUndo {
		t.Fatalf("unexpected invoke result: %+v (err=%v)", invokeRes, err)
	}
	out, _, code = runCLI(t, "--headless", "--json", "timer", "list")
	if code != 0 || !strings.Contains(out, `"kind": "focus"`) {
		t.Fatalf("expected running focus timer after invoke: %s", out)
	}

	out, errOut, code = runCLI(t, "--headless", "--json", "controls", "undo")
	if code != 0 || !strings.Contains(out, `"undone": true`) {
		t.Fatalf("controls undo failed (%d): %s %s", code, out, errOut)
	}
	out, _, code = runCLI(t, "--headless", "--json", "timer", "list")
	if code != 0 || strings.Contains(out, `"kind": "focus"`) {
		t.Fatalf("expected 0 focus timers after controls undo, got: %s", out)
	}

	// 4. controls unpin
	out, errOut, code = runCLI(t, "--headless", "--json", "controls", "unpin", "surface:control:timers:focus-25")
	if code != 0 {
		t.Fatalf("controls unpin failed (%d): %s %s", code, out, errOut)
	}
}
