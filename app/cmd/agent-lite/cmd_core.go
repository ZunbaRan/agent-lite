package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"agentlite/internal/applog"
	"agentlite/internal/control"
	"agentlite/internal/memory"
)

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// parseFlags allows subcommand flags to appear before or after positional
// arguments (e.g. `project create "Title" --scope isolated`), matching
// parseGlobalFlags ergonomics while respecting `--` termination.
func parseFlags(fs *flag.FlagSet, args []string) error {
	var flagArgs, posArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			trimmed := strings.TrimLeft(a, "-")
			name := trimmed
			hasEq := false
			if eq := strings.IndexByte(trimmed, '='); eq >= 0 {
				name = trimmed[:eq]
				hasEq = true
			}
			f := fs.Lookup(name)
			if f != nil {
				flagArgs = append(flagArgs, a)
				isBool := false
				if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
					isBool = true
				}
				if !hasEq && !isBool && i+1 < len(args) {
					i++
					flagArgs = append(flagArgs, args[i])
				}
				continue
			}
			// Unknown flag: forward to fs.Parse so it returns a clear flag error.
			flagArgs = append(flagArgs, a)
			continue
		}
		posArgs = append(posArgs, a)
	}
	reordered := append(flagArgs, posArgs...)
	return fs.Parse(reordered)
}

func (a *cliApp) cmdLogs(args []string) error {
	fs := newFlagSet("logs")
	tailN := fs.Int("tail", 80, "number of trailing log lines to show")
	shortN := fs.Int("n", 0, "alias for --tail")
	crash := fs.Bool("crash", false, "read crash.log instead of agent-lite.log")
	showPath := fs.Bool("path", false, "print log file paths only")
	if err := parseFlags(fs, args); err != nil {
		return control.ErrInvalidArg(err.Error())
	}
	if *shortN > 0 {
		*tailN = *shortN
	}
	dir := applog.DefaultLogDir()
	if strings.TrimSpace(a.opts.DataDir) != "" {
		dir = a.opts.DataDir + "/logs"
	}
	if *showPath {
		res := applog.Paths{
			Dir:       dir,
			AppLog:    dir + "/agent-lite.log",
			CrashLog:  dir + "/crash.log",
			DebugMode: applog.IsDebug(),
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "dir:   %s\napp:   %s\ncrash: %s\n", res.Dir, res.AppLog, res.CrashLog)
		return nil
	}
	path, lines, err := applog.ReadTail(dir, *crash, *tailN)
	if err != nil {
		return err
	}
	if a.opts.JSON {
		a.emitJSON(map[string]any{
			"path":  path,
			"crash": *crash,
			"lines": lines,
		})
		return nil
	}
	if len(lines) == 0 {
		fmt.Fprintf(a.out, "(empty) %s\n", path)
		return nil
	}
	for _, ln := range lines {
		fmt.Fprintln(a.out, ln)
	}
	return nil
}

func (a *cliApp) cmdStatus(_ []string) error {
	var res control.StatusResponse
	env, err := a.client.Do(a.ctx, http.MethodGet, "/v1/status", nil, &res)
	if err != nil {
		return err
	}
	if a.opts.JSON {
		a.emitJSON(res)
		return nil
	}
	fmt.Fprintf(a.out, "Agent Lite %s (%s, pid=%d)\n", res.Version, env.Transport, res.PID)
	fmt.Fprintf(a.out, "  mode:       %s\n", res.Mode)
	fmt.Fprintf(a.out, "  session:    %s (running=%v)\n", res.ActiveSessionID, res.Running)
	fmt.Fprintf(a.out, "  model:      %s (thinking=%s)\n", res.Model, res.Thinking)
	fmt.Fprintf(a.out, "  theme/lang: %s / %s\n", res.Theme, res.Language)
	if res.ContextTokens > 0 || res.HasKVHit {
		fmt.Fprintf(a.out, "  context:    %d / %d tokens (kv_hit=%d%%)\n", res.ContextTokens, res.ContextWindow, res.KVHitPct)
	}
	fmt.Fprintf(a.out, "  surfaces:   %d torn-out, %d open cards\n", res.TornOutCount, res.OpenCardsCount)
	fmt.Fprintf(a.out, "  memory:     %d projects, %d wiki pages, %d events, %d conflicts\n",
		res.MemoryStats.Projects, res.MemoryStats.WikiPages, res.MemoryStats.Events, res.MemoryStats.Conflicts)
	fmt.Fprintf(a.out, "  data:       %s\n", res.DataDir)
	return nil
}

func (a *cliApp) cmdMode(args []string) error {
	if len(args) == 0 {
		var st control.StatusResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/status", nil, &st); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(map[string]string{"mode": st.Mode})
			return nil
		}
		fmt.Fprintln(a.out, st.Mode)
		return nil
	}
	var res control.ModeResponse
	if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/mode", control.ModeRequest{
		Mode:   args[0],
		Source: "cli",
	}, &res); err != nil {
		return err
	}
	if a.opts.JSON {
		a.emitJSON(res)
		return nil
	}
	fmt.Fprintf(a.out, "mode: %s -> %s\n", res.Previous, res.Mode)
	return nil
}

func (a *cliApp) cmdSurface(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		fs := newFlagSet("surface list")
		onlyActive := fs.Bool("active", false, "only show currently torn-out surfaces")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		var res control.SurfacesResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/surfaces", nil, &res); err != nil {
			return err
		}
		if *onlyActive {
			if a.opts.JSON {
				a.emitJSON(map[string]any{"torn_out": res.TornOut})
				return nil
			}
			for _, t := range res.TornOut {
				fmt.Fprintf(a.out, "* %-28s %-18s %s\n", t.ID, t.Kind, t.Title)
			}
			return nil
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		torn := map[string]bool{}
		for _, t := range res.TornOut {
			torn[t.ID] = true
		}
		for _, sp := range res.Catalog {
			mark := " "
			if torn[sp.ID] {
				mark = "*"
			}
			fmt.Fprintf(a.out, "%s %-28s %-18s %s\n", mark, sp.ID, sp.Kind, sp.Title)
		}
		return nil

	case "tear-out", "tearout", "open", "pop":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite surface tear-out <surface-id>")
		}
		var res control.SurfaceStatus
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/surface/tear-out", control.SurfaceActionRequest{ID: args[1]}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "torn out %s (%s)\n", res.ID, res.FragmentID)
		return nil

	case "dock", "close":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite surface dock <surface-id>")
		}
		var res control.SurfaceDockResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/surface/dock", control.SurfaceActionRequest{ID: args[1]}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "docked %s -> %s\n", res.ID, res.BoardView)
		return nil

	default:
		return control.ErrInvalidArg("unknown surface subcommand: " + args[0] + " (use list|tear-out|dock)")
	}
}

func (a *cliApp) cmdChat(args []string) error {
	if len(args) == 0 {
		return control.ErrInvalidArg("usage: agent-lite chat <send|history> ...")
	}
	switch strings.ToLower(args[0]) {
	case "send":
		fs := newFlagSet("chat send")
		noWait := fs.Bool("no-wait", false, "return immediately without waiting for reply")
		steer := fs.Bool("steer", false, "steer active turn")
		stream := fs.Bool("stream", false, "stream deltas")
		timeoutStr := fs.String("timeout", "120s", "wait timeout")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		msg := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if msg == "" {
			return control.ErrInvalidArg("message text is required")
		}
		timeoutMs := 120000
		if d, err := time.ParseDuration(*timeoutStr); err == nil && d > 0 {
			timeoutMs = int(d.Milliseconds())
		}
		wait := !*noWait
		req := control.ChatSendRequest{
			Text:      msg,
			SessionID: a.opts.Session,
			Wait:      &wait,
			TimeoutMs: timeoutMs,
			Steer:     *steer,
			Stream:    *stream,
		}
		if *stream {
			res, err := a.client.ChatSendStream(a.ctx, req, func(ev control.StreamEvent) {
				if a.opts.JSON {
					b, _ := json.Marshal(ev)
					fmt.Fprintln(a.out, string(b))
					return
				}
				if ev.Type == "delta" {
					fmt.Fprint(a.out, ev.Text)
				}
			})
			if err != nil {
				return err
			}
			if !a.opts.JSON && !strings.HasSuffix(res.Text, "\n") {
				fmt.Fprintln(a.out)
			}
			return nil
		}
		var res control.ChatSendResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/chat/send", req, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		if res.Running {
			fmt.Fprintf(a.out, "sent to %s (running)\n", res.SessionID)
			return nil
		}
		fmt.Fprintln(a.out, res.Text)
		return nil

	case "history":
		fs := newFlagSet("chat history")
		limit := fs.Int("limit", 30, "max messages")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		sessID := a.opts.Session
		if sessID == "" {
			sessID = "main"
		}
		path := control.PathWithQuery("/v1/sessions/"+url.PathEscape(sessID)+"/messages", map[string]string{
			"limit": strconv.Itoa(*limit),
		})
		var res control.SessionMessagesResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		for _, m := range res.Messages {
			fmt.Fprintf(a.out, "[%s] %s\n", m.Role, m.Text)
		}
		return nil

	default:
		return control.ErrInvalidArg("unknown chat subcommand: " + args[0] + " (use send|history)")
	}
}

func (a *cliApp) cmdCompact(args []string) error {
	fs := newFlagSet("compact")
	instr := fs.String("instructions", "", "compaction instructions")
	if err := parseFlags(fs, args); err != nil {
		return control.ErrInvalidArg(err.Error())
	}
	instructions := strings.TrimSpace(*instr)
	if instructions == "" && fs.NArg() > 0 {
		instructions = strings.TrimSpace(strings.Join(fs.Args(), " "))
	}
	var res control.CompactResponse
	if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/compact", control.CompactRequest{
		SessionID:    a.opts.Session,
		Instructions: instructions,
	}, &res); err != nil {
		return err
	}
	if a.opts.JSON {
		a.emitJSON(res)
		return nil
	}
	fmt.Fprintf(a.out, "compacted session %s (%d -> %d tokens)\n", res.SessionID, res.TokensBefore, res.TokensAfter)
	return nil
}

func (a *cliApp) cmdSession(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		var res control.SessionsResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/sessions", nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		for _, s := range res.Sessions {
			mark := " "
			if s.ID == res.ActiveID {
				mark = "*"
			}
			synced := ""
			if s.Home == control.HomeServer {
				synced = " [synced: " + s.SyncMode + "]"
			}
			fmt.Fprintf(a.out, "%s %-18s %-10s %s (%d msgs)%s\n", mark, s.ID, s.Kind, s.Title, s.MsgCount, synced)
		}
		return nil

	case "new", "create":
		fs := newFlagSet("session new")
		kind := fs.String("kind", "side", "side or workbench")
		project := fs.String("project", "", "project slug")
		dir := fs.String("dir", "", "working directory")
		titleFlag := fs.String("title", "", "session title")
		var synced syncedFlag
		fs.Var(&synced, "synced", "keep the session on the team server: --synced or --synced=mac")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		title := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if title == "" {
			title = strings.TrimSpace(*titleFlag)
		}
		home := ""
		if synced.mode != "" {
			home = control.HomeServer
		}
		var res control.SessionSummary
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/sessions/new", control.NewSessionRequest{
			Kind:    *kind,
			Title:   title,
			Project: *project,
			WorkDir: *dir,
			Home:    home, SyncMode: synced.mode,
		}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "created session %s (%s): %s\n", res.ID, res.Kind, res.Title)
		a.printSyncedHint(res)
		return nil

	case "switch":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite session switch <id>")
		}
		var res control.SwitchSessionResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/sessions/switch", control.SwitchSessionRequest{ID: args[1]}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "active session: %s\n", res.ActiveID)
		return nil

	case "delete", "rm":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite session delete <id>")
		}
		var res control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodDelete, "/v1/sessions/"+url.PathEscape(args[1]), nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "deleted session %s\n", res.ID)
		return nil

	case "promote":
		return a.cmdSessionPromote(args[1:])

	case "stats":
		id := a.opts.Session
		if len(args) >= 2 {
			id = args[1]
		}
		if id == "" {
			id = "main"
		}
		var res control.SessionStatsResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/sessions/"+url.PathEscape(id)+"/stats", nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "session %s: model=%s thinking=%s msgs=%d ctx=%d/%d kv_hit=%d%%\n",
			res.SessionID, res.Model, res.Thinking, res.MsgCount, res.ContextTokens, res.ContextWindow, res.KVHitPct)
		return nil

	default:
		return control.ErrInvalidArg("unknown session subcommand: " + args[0] + " (use list|new|switch|delete|promote|stats)")
	}
}

func (a *cliApp) cmdSetting(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		var res control.SettingsListResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/settings", nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		for _, it := range res.Items {
			fmt.Fprintf(a.out, "%-20s %-12s %v\n", it.ID, it.Tab, it.Value)
		}
		return nil

	case "get":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite setting get <setting-id>")
		}
		var res control.SettingItemSnapshot
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/settings/"+url.PathEscape(args[1]), nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "%s = %v\n", res.ID, res.Value)
		return nil

	case "set":
		if len(args) < 3 {
			return control.ErrInvalidArg("usage: agent-lite setting set <setting-id> <value>")
		}
		val := parseCLIValue(strings.Join(args[2:], " "))
		var res control.SettingItemSnapshot
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/settings/"+url.PathEscape(args[1]), control.SetSettingRequest{Value: val}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "%s = %v\n", res.ID, res.Value)
		return nil

	default:
		return control.ErrInvalidArg("unknown setting subcommand: " + args[0] + " (use list|get|set)")
	}
}

func parseCLIValue(raw string) any {
	s := strings.TrimSpace(raw)
	switch strings.ToLower(s) {
	case "true":
		return true
	case "false":
		return false
	}
	if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
		var v any
		if json.Unmarshal([]byte(s), &v) == nil {
			return v
		}
	}
	return s
}

func (a *cliApp) cmdProject(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	if handled, err := a.cmdProjectTeam(args); handled {
		return err
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		fs := newFlagSet("project list")
		all := fs.Bool("all", false, "include archived projects")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		path := "/v1/projects"
		if *all {
			path += "?all=1"
		}
		var res control.ProjectsResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		mounted := map[string]bool{}
		for _, m := range res.Mounted {
			mounted[m] = true
		}
		for _, p := range res.Projects {
			mark := " "
			if mounted[p.ID] {
				mark = "*"
			}
			scope := p.Scope
			if scope == "" {
				scope = "personal"
			}
			fmt.Fprintf(a.out, "%s %-20s %-10s %s\n", mark, p.ID, scope, p.Title)
		}
		return nil

	case "create", "new":
		fs := newFlagSet("project create")
		id := fs.String("id", "", "project slug")
		dir := fs.String("dir", "", "external work dir")
		scope := fs.String("scope", "", "personal|shared|isolated")
		isolated := fs.Bool("isolated", false, "create as isolated project")
		summary := fs.String("summary", "", "project description")
		publish := fs.Bool("publish", false, "create a shared project on the connected team server")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		name := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if name == "" && *id == "" {
			return control.ErrInvalidArg("usage: agent-lite project create [--isolated] [--scope ...] <name>")
		}
		if *publish && strings.TrimSpace(*scope) == "" {
			*scope = "shared"
		}
		var res memory.ProjectMeta
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/projects", control.CreateProjectRequest{
			ID:       *id,
			Name:     name,
			Summary:  *summary,
			WorkDir:  *dir,
			Scope:    *scope,
			Isolated: *isolated,
			Publish:  *publish,
		}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "created project %s (%s)\n", res.ID, res.Scope)
		return nil

	case "scope":
		if len(args) < 3 {
			return control.ErrInvalidArg("usage: agent-lite project scope <project-id> <personal|shared|isolated>")
		}
		var res memory.ProjectMeta
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/projects/"+url.PathEscape(args[1])+"/scope", control.ProjectScopeRequest{
			Scope: args[2],
		}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "project %s scope: %s\n", res.ID, res.Scope)
		return nil

	case "mount":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite project mount <project-id>")
		}
		var res control.ProjectMountResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/projects/"+url.PathEscape(args[1])+"/mount", control.ProjectMountRequest{
			SessionID: a.opts.Session,
		}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "mounted %s on %s: %v\n", args[1], res.SessionID, res.Mounted)
		return nil

	case "unmount":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite project unmount <project-id>")
		}
		var res control.ProjectMountResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/projects/"+url.PathEscape(args[1])+"/unmount", control.ProjectMountRequest{
			SessionID: a.opts.Session,
		}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "unmounted %s from %s: %v\n", args[1], res.SessionID, res.Mounted)
		return nil

	case "delete", "rm", "purge":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite project delete <project-id>")
		}
		var res control.DeleteProjectResponse
		if _, err := a.client.Do(a.ctx, http.MethodDelete, "/v1/projects/"+url.PathEscape(args[1]), nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "deleted project %s\n", res.ID)
		return nil

	default:
		return control.ErrInvalidArg("unknown project subcommand: " + args[0] + " (use list|create|scope|mount|unmount|delete|info|publish|join|leave|pin|unpin|members|member)")
	}
}

func (a *cliApp) cmdCard(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		var res control.CardsListResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/cards", nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "arrange: %s (%d cards)\n", res.Arrange, len(res.Cards))
		for _, c := range res.Cards {
			fmt.Fprintf(a.out, "  %-10s %-24s %s\n", c.Instance, c.ID, c.Title)
		}
		return nil

	case "open":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite card open <frag-id>")
		}
		var res control.CardSummary
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/cards/open", control.OpenCardRequest{ID: args[1]}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "opened %s (%s)\n", res.ID, res.Instance)
		return nil

	case "close":
		fs := newFlagSet("card close")
		all := fs.Bool("all", false, "close all cards")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		id := ""
		if fs.NArg() > 0 {
			id = fs.Arg(0)
		}
		var res control.CloseCardResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/cards/close", control.CloseCardRequest{ID: id, All: *all}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "closed %d card(s)\n", res.Closed)
		return nil

	case "show":
		fs := newFlagSet("card show")
		title := fs.String("title", "", "card title")
		body := fs.String("body", "", "card body")
		tone := fs.String("tone", "", "card tone")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		b := *body
		if b == "" && fs.NArg() > 0 {
			b = strings.Join(fs.Args(), " ")
		}
		var res control.CardSummary
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/cards/show", control.ShowCardRequest{
			Title: *title,
			Body:  b,
			Tone:  *tone,
		}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "shown card: %s\n", res.Title)
		return nil

	case "arrange":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite card arrange <tidy|stack|group|free>")
		}
		var res control.ArrangeCardsResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/cards/arrange", control.ArrangeCardsRequest{Mode: args[1]}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "arrange: %s\n", res.Arrange)
		return nil

	default:
		return control.ErrInvalidArg("unknown card subcommand: " + args[0] + " (use list|open|close|show|arrange)")
	}
}
