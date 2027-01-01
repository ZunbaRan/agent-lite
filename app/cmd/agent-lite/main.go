// Command agent-lite is the full-parity CLI for Agent Lite.
// By default it connects to a running Agent Lite desktop instance over its
// user-only Unix domain socket (<dataDir>/control.sock, 0600), and seamlessly
// falls back to Standalone Headless Mode (or when --headless is passed) using
// the exact same Go core without GUI windows.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"agentlite/internal/control"
)

type globalOpts struct {
	JSON     bool
	Headless bool
	Live     bool
	DataDir  string
	Socket   string
	Session  string
}

type cliApp struct {
	ctx    context.Context
	opts   globalOpts
	client *control.Client
	out    io.Writer
	errOut io.Writer
}

func main() {
	control.HydrateProcessLoginPath()
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	opts, rest, showHelp, showVersion, err := parseGlobalFlags(args)
	if err != nil {
		writeErrOut(stdout, stderr, opts.JSON, err)
		return 2
	}
	if showVersion {
		if opts.JSON {
			writeJSON(stdout, map[string]any{"ok": true, "version": control.AppVersion})
		} else {
			fmt.Fprintf(stdout, "agent-lite %s\n", control.AppVersion)
		}
		return 0
	}
	if showHelp || len(rest) == 0 {
		printUsage(stdout)
		return 0
	}
	if rest[0] == "help" {
		printUsage(stdout)
		return 0
	}

	if opts.Headless && opts.Live {
		writeErrOut(stdout, stderr, opts.JSON, control.ErrInvalidArg("cannot specify both --headless and --live"))
		return 2
	}

	// `serve` runs a team server in the foreground. It is not a device: it
	// opens no control client and no headless backend.
	if strings.ToLower(strings.TrimSpace(rest[0])) == "serve" {
		ctx, cancel := serveContext()
		defer cancel()
		return runServe(ctx, opts, rest[1:], stdout, stderr, nil)
	}

	client, err := openClient(opts)
	if err != nil {
		writeErrOut(stdout, stderr, opts.JSON, err)
		return 1
	}
	defer client.Close()

	app := &cliApp{
		ctx:    context.Background(),
		opts:   opts,
		client: client,
		out:    stdout,
		errOut: stderr,
	}

	cmd := strings.ToLower(strings.TrimSpace(rest[0]))
	sub := rest[1:]
	if err := app.dispatch(cmd, sub); err != nil {
		writeErrOut(stdout, stderr, opts.JSON, err)
		return 1
	}
	return 0
}

func openClient(opts globalOpts) (*control.Client, error) {
	sockPath := strings.TrimSpace(opts.Socket)
	if sockPath == "" {
		sockPath = control.DefaultSocketPath(opts.DataDir)
	}

	if !opts.Headless {
		cli, err := control.NewUnixClient(sockPath)
		if err == nil {
			return cli, nil
		}
		if opts.Live {
			return nil, fmt.Errorf("live desktop app unavailable at %s: %w", sockPath, err)
		}
		if !errors.Is(err, control.ErrUnavailable) {
			return nil, err
		}
	}

	h, err := control.NewHeadless(control.HeadlessOptions{
		DataDir:  opts.DataDir,
		Isolated: strings.TrimSpace(opts.DataDir) != "" || strings.TrimSpace(os.Getenv("AGENT_LITE_DATA")) != "",
	})
	if err != nil {
		return nil, err
	}
	return control.NewInProcessClient(h, control.TransportHeadless, h.Close), nil
}

// parseGlobalFlags extracts global flags appearing anywhere in args (before or
// after subcommands), stopping at "--".
func parseGlobalFlags(args []string) (opts globalOpts, rest []string, help, version bool, err error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		switch {
		case a == "--json":
			opts.JSON = true
		case a == "--headless":
			opts.Headless = true
		case a == "--live":
			opts.Live = true
		case a == "-h" || a == "--help":
			help = true
		case a == "-v" || a == "--version":
			version = true
		case a == "--data":
			if i+1 >= len(args) {
				return opts, nil, false, false, control.ErrInvalidArg("--data requires a directory path")
			}
			i++
			opts.DataDir = args[i]
		case strings.HasPrefix(a, "--data="):
			opts.DataDir = strings.TrimPrefix(a, "--data=")
		case a == "--socket":
			if i+1 >= len(args) {
				return opts, nil, false, false, control.ErrInvalidArg("--socket requires a path")
			}
			i++
			opts.Socket = args[i]
		case strings.HasPrefix(a, "--socket="):
			opts.Socket = strings.TrimPrefix(a, "--socket=")
		case a == "--session":
			if i+1 >= len(args) {
				return opts, nil, false, false, control.ErrInvalidArg("--session requires an id")
			}
			i++
			opts.Session = args[i]
		case strings.HasPrefix(a, "--session="):
			opts.Session = strings.TrimPrefix(a, "--session=")
		default:
			rest = append(rest, a)
		}
	}
	return opts, rest, help, version, nil
}

func (a *cliApp) dispatch(cmd string, args []string) error {
	switch cmd {
	case "status":
		return a.cmdStatus(args)
	case "mode":
		return a.cmdMode(args)
	case "surface", "surfaces":
		return a.cmdSurface(args)
	case "control", "controls":
		return a.cmdControls(args)
	case "chat":
		return a.cmdChat(args)
	case "compact":
		return a.cmdCompact(args)
	case "session", "sessions":
		return a.cmdSession(args)
	case "setting", "settings":
		return a.cmdSetting(args)
	case "project", "projects":
		return a.cmdProject(args)
	case "card", "cards":
		return a.cmdCard(args)
	case "todo", "todos":
		return a.cmdTodo(args)
	case "note", "notes":
		return a.cmdNote(args)
	case "reminder", "reminders":
		return a.cmdReminder(args)
	case "timer", "timers":
		return a.cmdTimer(args)
	case "schedule", "schedules":
		return a.cmdSchedule(args)
	case "inbox":
		return a.cmdInbox(args)
	case "idea", "ideas":
		return a.cmdIdea(args)
	case "artifact", "artifacts":
		return a.cmdArtifact(args)
	case "studio":
		return a.cmdStudio(args)
	case "clip", "clips":
		return a.cmdClip(args)
	case "skill", "skills":
		return a.cmdSkill(args)
	case "mcp":
		return a.cmdMCP(args)
	case "quick", "calc":
		return a.cmdQuick(args)
	case "memory", "mem":
		return a.cmdMemory(args)
	case "identity":
		return a.cmdIdentity(args)
	case "bot", "bots":
		return a.cmdBot(args)
	case "group", "groups":
		return a.cmdGroup(args)
	case "coord":
		return a.cmdCoord(args)
	case "logs", "log":
		return a.cmdLogs(args)
	case "server":
		return a.cmdServer(args)
	case "device":
		return a.cmdDevice(args)
	case "im":
		return a.cmdIM(args)
	default:
		return control.ErrInvalidArg("unknown command: " + cmd + " (run `agent-lite --help`)")
	}
}

func (a *cliApp) emitJSON(v any) {
	writeJSON(a.out, v)
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeErrOut(stdout, stderr io.Writer, asJSON bool, err error) {
	var ae *control.APIError
	if !errors.As(err, &ae) || ae == nil {
		ae = &control.APIError{Code: control.CodeInternal, Message: err.Error()}
	}
	if asJSON {
		writeJSON(stdout, control.Envelope{OK: false, Error: ae})
		return
	}
	fmt.Fprintf(stderr, "error: %s\n", err.Error())
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `agent-lite — Full-Parity CLI for Agent Lite (Live IPC + Standalone Headless)

Global flags (accepted before or after subcommands):
  --json              Emit machine-readable JSON to stdout
  --headless          Force standalone headless mode (skip Unix socket probe)
  --live              Require live desktop app IPC (fail if not running)
  --data <dir>        Override data directory (also honors AGENT_LITE_DATA)
  --socket <path>     Override Unix control socket path
  --session <id>      Target session ID (defaults to active session)

Commands:
  status
  mode [lite|chat|board|hide]
  surface   list | tear-out <surface-id> | dock <surface-id>
  controls  list [--app <id>] | inspect <control-uri> | invoke [--args '<json>'] <uri>
            pin <control-uri> | unpin <control-uri> | undo [--app <id>] [<ledger-id>]
  chat      send [--stream] [--no-wait] [--steer] [--timeout 60s] <message>
            history [--limit 30]
  compact   [--instructions <text>] [instructions...]
  session   list | new [--kind side|workbench] [--project <id>] [--dir <path>] [--synced[=server|mac]] <title>
            switch <id> | delete <id> | stats [<id>]
            promote <id> [--full] [--to server|mac] [--title T]   continue a local session as a synced one
  setting   list | get <setting-id> | set <setting-id> <value>
  project   list [--all] | create [--dir <path>] [--scope personal|shared|isolated] [--isolated] <name>
            scope <id> <scope> | mount <id> | unmount <id> | delete <id>
            info <id> | publish <id> | join <id> | leave <id> [--quit] | pin <id> | unpin <id>
            members <id> | member add <id> <user> [--role owner|editor|viewer] | member rm <id> <user>
            snapshots <id> | snapshot share [--session <id>] [--project <id>] [--from N] [--to M] [--title T]
            snapshot show <snap-id> | snapshot fork <snap-id> | snapshot rm <id> <snap-id>
            proposals <id> [--status ...] | proposal apply|reject|withdraw <id> <prop-id> [--force]
            artifacts <id> | artifact publish <id> (<file> | --artifact <artifact-id>) [--title T]
            write-mode <id> [propose|private]
  todo      list [--filter today|open|done|all|overdue] | add [--due ...] [--priority ...] [--project ...] <title>
            toggle <id> | rm <id>
  note      list [--q ...] | add [--title ...] [--tag ...] <body> | rm <id>
  reminder  list [--all] | add --at <rfc3339|10m> <text> | rm <id>
  timer     list | start [--label ...] <duration> | stop <id>
  schedule  list [--all] | add [--mode prompt|check_script] [--script <js>] --cron <expr> --name <name> [<prompt>]
            test [--script <js> | --script-file <path>] | rm <id>
  inbox     list | add <title> | resolve <id> | rm <id>
  idea      list | scan | dismiss <id>
  artifact  list [--kind cards|files|all] | rm <id>
  studio    scan [<workspace-dir>] | check <artifact-dir> | inspect <artifact-dir>
  clip      list [--q ...] | add <text> | rm <id>
  skill     list | enable <name> | disable <name>
  mcp       list | enable <name> | disable <name>
  memory    search <query> | profile [set|append <text>] | wiki [--project <id>] [<slug>]
            events | conflicts [--project <id>] | resolve <slug> <resolution>
            dream [propose|list|apply <id>|discard <id>] | rules [toggle <slug> <on|off>]
  card      list | open <frag-id> | close [<frag-id>|--all] | show --title <t> --body <b> | arrange <tidy|stack|group|free>
  identity  [get|set <name>|--clear]
  bot       [list|create <name> [--handle h] [--role r] [--private]|update <id>|stop <id>|delete <id>]
  group     [list|create <name> [--mode admin|everyone] [--members ...]|invite <gid> <bid>|remove <gid> <bid>|post <gid> <msg>]
  coord     [status|waits [<bot_id>]|resume <work_id>|stop <work_id>|--bot <bot_id>]
  im        [contacts|discover|knock <url>|knocks|approve <id>|chats|dm <user>|group <title>|send <cid> <msg>|messages <cid>|secretary|triage|liaison <user> <q>]
  quick     <expr>

Team server:
  serve     [--listen :19880] [--data <dir>] [--name "Agent Lite Team"] [--server-shell on|off] [--idle-unload 30m]
            Run a multi-user team server in the foreground (web console at its address)
  server    join <url> --code <code> [--name <display>] [--handle <handle>] [--password-stdin]
            login <url> --handle <handle>    sign in to your account from another device
            password                         set or change your own password
            status | leave | invite [--role member|admin] [--ttl 72h]
            user create <handle> [--name <display>] [--role member|admin] [--code]
            user role <handle> member|admin | user reset-password <handle>
            user enable <handle> | user disable <handle>    (admin; --code: a sign-in code, no password)
            Passwords are asked for at a hidden prompt. For scripts: --password-stdin or
            AGENT_LITE_PASSWORD (--password <pw> also works, but stays in the shell history)
            users | devices | revoke <device_id>
  device    status | attach [--thread <id>]
            Run the device tools of your synced sessions on this computer until Ctrl+C;
            --thread first binds that session to this computer
`)
}
