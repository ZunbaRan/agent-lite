package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/control"
)

// giveTranscript gives a stored session a transcript file. The fake agent
// writes none.
func giveTranscript(t *testing.T, dataDir, sessionID string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "session.jsonl")
	lines := `{"type":"session","id":"cli-1","timestamp":"2026-01-01T00:00:00Z","cwd":"/work"}
{"type":"message","timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":"remember the plan","timestamp":1}}
{"type":"message","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"noted"}],"timestamp":2}}
`
	if err := os.WriteFile(file, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(dataDir, "data", "sessions.json")
	raw, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	var disk map[string]any
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatal(err)
	}
	found := false
	list, _ := disk["sessions"].([]any)
	for _, item := range list {
		if rec, ok := item.(map[string]any); ok && rec["id"] == sessionID {
			rec["session_file"], found = file, true
		}
	}
	if !found {
		t.Fatalf("session %s is not in %s: %s", sessionID, index, raw)
	}
	if raw, err = json.Marshal(disk); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestCLISyncedSessionsAndDeviceAttach walks through what a user without the
// desktop app does with synced sessions.
func TestCLISyncedSessionsAndDeviceAttach(t *testing.T) {
	t.Setenv("AGENT_LITE_FAKE", "1")
	dataDir := t.TempDir()
	t.Setenv("AGENT_LITE_DATA", dataDir)
	cli := func(args ...string) string {
		t.Helper()
		out, errOut, code := runCLI(t, append([]string{"--headless"}, args...)...)
		if code != 0 {
			t.Fatalf("%v failed (%d): %s %s", args, code, out, errOut)
		}
		return out
	}
	session := func(args ...string) control.SessionSummary {
		t.Helper()
		var s control.SessionSummary
		if out := cli(append([]string{"--json"}, args...)...); json.Unmarshal([]byte(out), &s) != nil || s.ID == "" {
			t.Fatalf("%v printed no session: %s", args, out)
		}
		return s
	}

	// ---- Not connected ----
	if out := cli("device", "status"); !strings.Contains(out, "not connected") {
		t.Fatalf("device status: %s", out)
	}
	for _, args := range [][]string{{"device", "attach"}, {"session", "new", "--synced", "Nowhere"}, {"device", "fly"}, {"session", "promote"}} {
		if _, _, code := runCLI(t, append([]string{"--headless"}, args...)...); code == 0 {
			t.Fatalf("%v must fail without a team server", args)
		}
	}

	srv := startServeCommand(t, t.TempDir())
	cli("server", "join", srv.LocalURL(), "--code", srv.BootstrapCode(), "--name", "Ada", "--handle", "ada")

	// ---- Local by default, synced when asked ----
	local := session("session", "new", "Local", "notes")
	if local.Home != "" || local.ServerID != "" {
		t.Fatalf("a plain session is synced: %+v", local)
	}
	server := session("session", "new", "--synced", "--title", "On the server")
	if server.Home != control.HomeServer || server.SyncMode != control.SyncModeServer || server.ServerID == "" || server.Title != "On the server" {
		t.Fatalf("--synced: %+v", server)
	}
	mac := session("session", "new", "--synced=mac", "With", "tools")
	if mac.SyncMode != control.SyncModeDevice || mac.BoundDevice == "" || mac.Title != "With tools" {
		t.Fatalf("--synced=mac: %+v", mac)
	}
	if out := cli("session", "list"); !strings.Contains(out, "[synced: server]") || !strings.Contains(out, "[synced: device]") {
		t.Fatalf("session list: %s", out)
	}

	// ---- Promote keeps the local session ----
	if _, _, code := runCLI(t, "--headless", "session", "promote", local.ID); code == 0 {
		t.Fatal("a session without messages has nothing to promote")
	}
	giveTranscript(t, dataDir, local.ID)
	up := session("session", "promote", local.ID, "--title", "Promoted")
	if up.Home != control.HomeServer || up.ForkedFrom != local.ID || up.Title != "Promoted" {
		t.Fatalf("promote: %+v", up)
	}
	if out := cli("session", "list"); !strings.Contains(out, local.ID) || !strings.Contains(out, "Promoted") {
		t.Fatalf("session list after the promote: %s", out)
	}

	// ---- device attach keeps this process an executor until it is stopped ----
	h, err := control.NewHeadless(control.HeadlessOptions{DataDir: dataDir, Isolated: true, FakeAgent: true})
	if err != nil {
		t.Fatalf("NewHeadless: %v", err)
	}
	client := control.NewInProcessClient(h, control.TransportHeadless, h.Close)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out bytes.Buffer
	app := &cliApp{ctx: ctx, client: client, out: &out, errOut: io.Discard}
	ready := false
	if err := app.attachDevice(ctx, mac.ID, func() { ready = true; cancel() }); err != nil {
		t.Fatalf("device attach: %v", err)
	}
	if !ready || !strings.Contains(out.String(), mac.ServerID) || !strings.Contains(out.String(), "attached to CLI Team") {
		t.Fatalf("device attach (ready %v): %s", ready, out.String())
	}
	if text := cli("device", "status"); !strings.Contains(text, mac.ServerID) {
		t.Fatalf("device status does not list the binding: %s", text)
	}
}
