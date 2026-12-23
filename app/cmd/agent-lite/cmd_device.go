package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"agentlite/internal/control"
)

// syncedFlag is --synced (server only) or --synced=mac (tools run here).
type syncedFlag struct{ mode string }

func (f *syncedFlag) String() string   { return f.mode }
func (f *syncedFlag) IsBoolFlag() bool { return true }

func (f *syncedFlag) Set(v string) error {
	if v == "false" {
		f.mode = ""
		return nil
	}
	mode, err := parseSyncMode(v)
	if err != nil {
		return err
	}
	f.mode = mode
	return nil
}

func parseSyncMode(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "true", "server":
		return control.SyncModeServer, nil
	case "mac", "device", "this-device":
		return control.SyncModeDevice, nil
	}
	return "", fmt.Errorf("expected server or mac, got %q", v)
}

// printSyncedHint says what a headless device-mode session still needs.
func (a *cliApp) printSyncedHint(s control.SessionSummary) {
	if s.Home != control.HomeServer {
		return
	}
	fmt.Fprintf(a.out, "synced thread %s, mode %s\n", s.ServerID, s.SyncMode)
	if s.SyncMode == control.SyncModeDevice && a.client.Transport() == control.TransportHeadless {
		fmt.Fprintln(a.out, "its tools run on this computer while the desktop app or `agent-lite device attach` is running")
	}
}

func (a *cliApp) cmdSessionPromote(args []string) error {
	fs := newFlagSet("session promote")
	full := fs.Bool("full", false, "upload the whole transcript instead of a brief")
	to := fs.String("to", "server", "server or mac")
	title := fs.String("title", "", "title of the synced session")
	if err := parseFlags(fs, args); err != nil {
		return control.ErrInvalidArg(err.Error())
	}
	id := strings.TrimSpace(fs.Arg(0))
	if id == "" {
		id = strings.TrimSpace(a.opts.Session)
	}
	if id == "" || fs.NArg() > 1 {
		return control.ErrInvalidArg("usage: agent-lite session promote <id> [--full] [--to server|mac] [--title T]")
	}
	mode, err := parseSyncMode(*to)
	if err != nil {
		return control.ErrInvalidArg("--to: " + err.Error())
	}
	res, err := a.client.PromoteSession(a.ctx, control.PromoteSessionRequest{SessionID: id, Full: *full, SyncMode: mode, Title: *title})
	if err != nil {
		return err
	}
	if a.opts.JSON {
		a.emitJSON(res)
		return nil
	}
	what := "a handoff brief"
	if *full {
		what = "the full transcript"
	}
	fmt.Fprintf(a.out, "promoted %s to %s with %s; the local session is unchanged\n", id, res.ID, what)
	a.printSyncedHint(res)
	return nil
}

func (a *cliApp) cmdDevice(args []string) error {
	if len(args) == 0 {
		args = []string{"status"}
	}
	switch strings.ToLower(args[0]) {
	case "status":
		st, err := a.client.DeviceExecutorStatus(a.ctx)
		if err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(st)
			return nil
		}
		if !st.Connected {
			fmt.Fprintln(a.out, "not connected to a team server")
			return nil
		}
		link := "offline"
		if st.LinkConnected {
			link = "online"
		}
		fmt.Fprintf(a.out, "device %s (%s) on %s: %s, %d running call(s)\n", st.DeviceName, st.DeviceID, st.ServerName, link, st.RunningCalls)
		for _, b := range st.Bindings {
			fmt.Fprintf(a.out, "  %-28s %s\n", b.ThreadID, b.Cwd)
		}
		return nil

	case "attach":
		fs := newFlagSet("device attach")
		thread := fs.String("thread", "", "synced session to bind to this computer first")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() > 0 {
			return control.ErrInvalidArg("usage: agent-lite device attach [--thread <id>]")
		}
		ctx, cancel := serveContext()
		defer cancel()
		id := strings.TrimSpace(*thread)
		if id == "" {
			id = strings.TrimSpace(a.opts.Session)
		}
		return a.attachDevice(ctx, id, nil)
	}
	return control.ErrInvalidArg("unknown device subcommand: " + args[0] + " (use status|attach)")
}

// attachDevice keeps this process an executor until ctx ends. With the
// desktop app running the app already is one, so it only binds the thread.
// onReady, when set, is called once the server is reached (tests).
func (a *cliApp) attachDevice(ctx context.Context, threadID string, onReady func()) error {
	st, err := a.client.DeviceExecutorStatus(ctx)
	if err != nil {
		return err
	}
	if !st.Connected {
		return control.ErrInvalidArg("this device is not connected to a team server; run `agent-lite server join` first")
	}
	if threadID != "" {
		res, err := a.client.RebindSessionDevice(ctx, threadID, "")
		if err != nil {
			return err
		}
		if !a.opts.JSON {
			fmt.Fprintf(a.out, "thread %s runs its tools in %s\n", res.ServerID, res.WorkDir)
		}
	}
	if a.client.Transport() != control.TransportHeadless {
		if a.opts.JSON {
			a.emitJSON(st)
		} else {
			fmt.Fprintln(a.out, "the desktop app is running and serves this device")
		}
		return nil
	}
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	online, first := false, true
	for {
		cur, err := a.client.DeviceExecutorStatus(ctx)
		if ctx.Err() != nil {
			return nil // stopped with Ctrl+C
		}
		if err != nil {
			return err
		}
		if !cur.Connected {
			return control.ErrInvalidArg("this device left the team server")
		}
		if cur.LinkConnected != online || (first && !cur.LinkConnected) {
			online = cur.LinkConnected
			switch {
			case a.opts.JSON:
				a.emitJSON(cur)
			case online:
				fmt.Fprintf(a.out, "attached to %s as %s with %d bound thread(s); Ctrl+C to stop\n", cur.ServerName, cur.DeviceName, len(cur.Bindings))
			default:
				fmt.Fprintln(a.out, "waiting for the team server…")
			}
			if online && onReady != nil {
				onReady()
				onReady = nil
			}
		}
		first = false
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}
