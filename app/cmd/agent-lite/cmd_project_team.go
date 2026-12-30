package main

import (
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"

	"agentlite/internal/control"
	"agentlite/internal/project"
)

// The Team Project subcommands of `agent-lite project`:
//
//	info <id> | publish <id> | join <id> | leave <id> [--quit]
//	pin <id> | unpin <id> | members <id>
//	member add <id> <user> [--role editor] | member rm <id> <user>
//	snapshots <id>
//	snapshot share [--project <id>] [--session <sid>] [--from N] [--to M] [--title T] [--note N]
//	snapshot show <snap-id> | snapshot fork <snap-id> [--title T] | snapshot rm <id> <snap-id>
//	proposals <id> [--status pending|applied|rejected|withdrawn|all]
//	proposal apply <id> <prop-id> [--force] | proposal reject|withdraw <id> <prop-id>
//	artifacts <id>
//	artifact publish <id> (<file> | --artifact <artifact-id>) [--title T] [--note N]
//	write-mode <id> [propose|private]

// cmdProjectTeam runs a Team Project subcommand. handled is false for every
// other subcommand, which cmdProject then serves as before.
func (a *cliApp) cmdProjectTeam(args []string) (handled bool, err error) {
	sub := strings.ToLower(args[0])
	rest := args[1:]
	route := func(id, verb string) string {
		return "/v1/projects/" + url.PathEscape(id) + "/" + verb
	}
	one := func(usage string) (string, error) {
		if len(rest) < 1 || strings.TrimSpace(rest[0]) == "" {
			return "", control.ErrInvalidArg("usage: agent-lite project " + usage)
		}
		return rest[0], nil
	}

	switch sub {
	case "info", "show":
		id, err := one("info <project-id>")
		if err != nil {
			return true, err
		}
		var res project.Info
		if _, err := a.client.Do(a.ctx, http.MethodGet, route(id, "info"), nil, &res); err != nil {
			return true, err
		}
		return true, a.printProjectInfo(res)

	case "publish":
		id, err := one("publish <project-id>")
		if err != nil {
			return true, err
		}
		var res project.Info
		if _, err := a.client.Do(a.ctx, http.MethodPost, route(id, "publish"), nil, &res); err != nil {
			return true, err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return true, nil
		}
		fmt.Fprintf(a.out, "published %s as team project %s (%q)\n", id, res.ID, res.Title)
		fmt.Fprintf(a.out, "  project:%s still resolves to it\n", id)
		return true, nil

	case "lan-share":
		fs := newFlagSet("project lan-share")
		role := fs.String("role", "editor", "default role for LAN peers: editor|viewer")
		if err := parseFlags(fs, rest); err != nil {
			return true, control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() != 1 {
			return true, control.ErrInvalidArg("usage: agent-lite project lan-share <project-id> [--role editor|viewer]")
		}
		var res control.ProjectLANShareResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, route(fs.Arg(0), "lan-share"), control.ProjectLANShareRequest{Role: *role}, &res); err != nil {
			return true, err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return true, nil
		}
		fmt.Fprintf(a.out, "LAN sharing active for project %s (role: %s)\n", res.ProjectID, res.Role)
		fmt.Fprintf(a.out, "  invite link: %s\n", res.InviteLink)
		if res.WebCollabURL != "" {
			fmt.Fprintf(a.out, "  web collab:  %s\n", res.WebCollabURL)
		}
		return true, nil

	case "lan-unshare":
		id, err := one("lan-unshare <project-id>")
		if err != nil {
			return true, err
		}
		var res control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, route(id, "lan-unshare"), nil, &res); err != nil {
			return true, err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return true, nil
		}
		fmt.Fprintf(a.out, "stopped LAN sharing for project %s\n", res.ID)
		return true, nil

	case "join":
		id, err := one("join <team-project-id>")
		if err != nil {
			return true, err
		}
		var res project.Info
		if _, err := a.client.Do(a.ctx, http.MethodPost, route(id, "join"), nil, &res); err != nil {
			return true, err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return true, nil
		}
		fmt.Fprintf(a.out, "joined team project %s (%q) as %s\n", res.ID, res.Title, res.MyRole)
		return true, nil

	case "leave":
		fs := newFlagSet("project leave")
		quit := fs.Bool("quit", false, "also give up the membership on the server")
		if err := parseFlags(fs, rest); err != nil {
			return true, control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() != 1 {
			return true, control.ErrInvalidArg("usage: agent-lite project leave <team-project-id> [--quit]")
		}
		var res control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, route(fs.Arg(0), "leave"), control.ProjectLeaveRequest{Quit: *quit}, &res); err != nil {
			return true, err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return true, nil
		}
		fmt.Fprintf(a.out, "left team project %s (its copy on this device is removed)\n", res.ID)
		return true, nil

	case "pin", "unpin":
		id, err := one(sub + " <team-project-id>")
		if err != nil {
			return true, err
		}
		var res project.Info
		if _, err := a.client.Do(a.ctx, http.MethodPost, route(id, "pin"), control.ProjectPinRequest{Pinned: sub == "pin"}, &res); err != nil {
			return true, err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return true, nil
		}
		if sub == "pin" {
			fmt.Fprintf(a.out, "%s is kept for offline use: every file is on this device\n", res.ID)
		} else {
			fmt.Fprintf(a.out, "%s is no longer kept for offline use\n", res.ID)
		}
		return true, nil

	case "members":
		id, err := one("members <project-id>")
		if err != nil {
			return true, err
		}
		var res control.ProjectMembersResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, route(id, "members"), nil, &res); err != nil {
			return true, err
		}
		return true, a.printProjectMembers(res)

	case "member":
		if len(rest) == 0 {
			return true, control.ErrInvalidArg("usage: agent-lite project member add <project-id> <user> [--role editor] | member rm <project-id> <user>")
		}
		switch strings.ToLower(rest[0]) {
		case "add", "set":
			fs := newFlagSet("project member add")
			role := fs.String("role", "editor", "owner|editor|viewer")
			if err := parseFlags(fs, rest[1:]); err != nil {
				return true, control.ErrInvalidArg(err.Error())
			}
			if fs.NArg() != 2 {
				return true, control.ErrInvalidArg("usage: agent-lite project member add <project-id> <user> [--role owner|editor|viewer]")
			}
			var res control.ProjectMembersResponse
			if _, err := a.client.Do(a.ctx, http.MethodPost, route(fs.Arg(0), "members"),
				control.ProjectMemberRequest{User: fs.Arg(1), Role: *role}, &res); err != nil {
				return true, err
			}
			return true, a.printProjectMembers(res)
		case "rm", "remove", "delete":
			if len(rest) != 3 {
				return true, control.ErrInvalidArg("usage: agent-lite project member rm <project-id> <user>")
			}
			var res control.ProjectMembersResponse
			user := strings.TrimPrefix(strings.TrimSpace(rest[2]), "@")
			if _, err := a.client.Do(a.ctx, http.MethodDelete, route(rest[1], "members")+"/"+url.PathEscape(user), nil, &res); err != nil {
				return true, err
			}
			return true, a.printProjectMembers(res)
		}
		return true, control.ErrInvalidArg("unknown project member subcommand: " + rest[0] + " (use add|rm)")
	}
	return a.cmdProjectCollab(sub, rest, route)
}

// cmdProjectCollab runs the snapshot, proposal and deliverable subcommands.
func (a *cliApp) cmdProjectCollab(sub string, rest []string, route func(id, verb string) string) (handled bool, err error) {
	usage := func(text string) (bool, error) {
		return true, control.ErrInvalidArg("usage: agent-lite project " + text)
	}
	// do sends a request and prints the answer: as JSON with --json, and with
	// text otherwise.
	do := func(method, path string, in, out any, text func()) (bool, error) {
		if _, err := a.client.Do(a.ctx, method, path, in, out); err != nil {
			return true, err
		}
		if a.opts.JSON {
			a.emitJSON(out)
			return true, nil
		}
		text()
		return true, nil
	}
	verb := ""
	if len(rest) > 0 {
		verb = strings.ToLower(rest[0])
	}

	switch sub {
	case "snapshots":
		if len(rest) != 1 {
			return usage("snapshots <project-id>")
		}
		var res project.SnapshotsResponse
		return do(http.MethodGet, route(rest[0], "snapshots"), nil, &res, func() {
			if len(res.Snapshots) == 0 {
				fmt.Fprintln(a.out, "no shared snapshots")
			}
			for _, s := range res.Snapshots {
				fmt.Fprintf(a.out, "%s  %s  @%s  %d messages  %s\n", s.ID, s.CreatedAt.Local().Format("2006-01-02 15:04"), s.Author.Handle, s.MessageCount, s.Title)
				if s.Note != "" {
					fmt.Fprintf(a.out, "    %s\n", s.Note)
				}
			}
		})

	case "snapshot":
		switch verb {
		case "share":
			fs := newFlagSet("project snapshot share")
			var req control.ShareSnapshotRequest
			fs.StringVar(&req.SessionID, "session", "", "thread to share (defaults to the active one)")
			pid := fs.String("project", "-", "team project (defaults to the thread's own)")
			fs.IntVar(&req.From, "from", 0, "first message, counted from 1")
			fs.IntVar(&req.To, "to", 0, "last message, inclusive")
			fs.StringVar(&req.Title, "title", "", "snapshot title")
			fs.StringVar(&req.Note, "note", "", "why you are sharing it")
			if err := parseFlags(fs, rest[1:]); err != nil {
				return true, control.ErrInvalidArg(err.Error())
			}
			if fs.NArg() != 0 {
				return usage("snapshot share [--project <id>] [--session <session-id>] [--from N] [--to M] [--title T] [--note N]")
			}
			var res project.SnapshotMeta
			return do(http.MethodPost, route(*pid, "snapshots"), req, &res, func() {
				fmt.Fprintf(a.out, "shared %s (%d messages) with %s: %s\n", res.ID, res.MessageCount, res.ProjectID, res.Title)
			})
		case "show", "fork":
			fs := newFlagSet("project snapshot " + verb)
			pid := fs.String("project", "-", "team project (defaults to every joined one)")
			title := fs.String("title", "", "title of the new thread (fork)")
			if err := parseFlags(fs, rest[1:]); err != nil {
				return true, control.ErrInvalidArg(err.Error())
			}
			if fs.NArg() != 1 {
				return usage("snapshot " + verb + " <snapshot-id> [--project <id>]")
			}
			path := route(*pid, "snapshots") + "/" + url.PathEscape(fs.Arg(0))
			if verb == "show" {
				var res project.Snapshot
				return do(http.MethodGet, path, nil, &res, func() {
					fmt.Fprintf(a.out, "%s  @%s  %s\n", res.ID, res.Author.Handle, res.Title)
					for i, m := range res.Messages {
						fmt.Fprintf(a.out, "\n[%d] %s\n%s\n", i+1, m.Role, m.Text)
						for _, tl := range m.Tools {
							fmt.Fprintf(a.out, "  - %s\n", tl)
						}
					}
				})
			}
			var res control.SessionSummary
			return do(http.MethodPost, path+"/fork", control.ForkSnapshotRequest{Title: *title}, &res, func() {
				fmt.Fprintf(a.out, "forked into your private thread %s (%q), from a snapshot by %s\n", res.ID, res.Title, res.ForkedFromTitle)
			})
		case "rm", "remove", "delete":
			if len(rest) != 3 {
				return usage("snapshot rm <project-id> <snapshot-id>")
			}
			var res control.DeleteResponse
			return do(http.MethodDelete, route(rest[1], "snapshots")+"/"+url.PathEscape(rest[2]), nil, &res, func() {
				fmt.Fprintf(a.out, "deleted snapshot %s\n", res.ID)
			})
		}
		return usage("snapshot share|show|fork|rm")

	case "proposals":
		fs := newFlagSet("project proposals")
		status := fs.String("status", project.ProposalPending, "pending|applied|rejected|withdrawn|all")
		if err := parseFlags(fs, rest); err != nil {
			return true, control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() != 1 {
			return usage("proposals <project-id> [--status pending|applied|rejected|withdrawn|all]")
		}
		if *status == "all" {
			*status = ""
		}
		var res project.ProposalsResponse
		return do(http.MethodGet, control.PathWithQuery(route(fs.Arg(0), "proposals"), map[string]string{"status": *status}), nil, &res, func() {
			if len(res.Proposals) == 0 {
				fmt.Fprintln(a.out, "no proposals")
			}
			for _, p := range res.Proposals {
				fmt.Fprintf(a.out, "%s  %-9s  @%s  %s %s\n", p.ID, p.Status, p.Author.Handle, p.Op, p.Path)
			}
		})

	case "proposal":
		switch verb {
		case project.DecisionApply, project.DecisionReject, project.DecisionWithdraw:
		default:
			return usage("proposal apply|reject|withdraw <project-id> <proposal-id> [--force]")
		}
		fs := newFlagSet("project proposal " + verb)
		force := fs.Bool("force", false, "apply over a newer version of the file")
		if err := parseFlags(fs, rest[1:]); err != nil {
			return true, control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() != 2 {
			return usage("proposal " + verb + " <project-id> <proposal-id>")
		}
		var res project.Proposal
		return do(http.MethodPost, route(fs.Arg(0), "proposals")+"/"+url.PathEscape(fs.Arg(1))+"/"+verb, project.ProposalApplyRequest{Force: *force}, &res, func() {
			fmt.Fprintf(a.out, "%s is %s\n", res.ID, res.Status)
		})

	case "artifacts":
		if len(rest) != 1 {
			return usage("artifacts <project-id>")
		}
		var res project.ArtifactsResponse
		return do(http.MethodGet, route(rest[0], "artifacts"), nil, &res, func() {
			if len(res.Artifacts) == 0 {
				fmt.Fprintln(a.out, "no shared deliverables")
			}
			for _, d := range res.Artifacts {
				fmt.Fprintf(a.out, "%s  v%d  %-9s %s  %s\n", d.ID, d.Revision, d.Kind, d.Author, d.Title)
			}
		})

	case "artifact":
		const text = "artifact publish <project-id> (<file> | --artifact <artifact-id>) [--title T] [--note N]"
		if verb != "publish" {
			return usage(text)
		}
		fs := newFlagSet("project artifact publish")
		var req control.PublishArtifactRequest
		fs.StringVar(&req.ArtifactID, "artifact", "", "artifact of your library")
		fs.StringVar(&req.Title, "title", "", "title of the deliverable")
		fs.StringVar(&req.Note, "note", "", "note of the first revision")
		if err := parseFlags(fs, rest[1:]); err != nil {
			return true, control.ErrInvalidArg(err.Error())
		}
		switch {
		case fs.NArg() == 1 && req.ArtifactID != "":
		case fs.NArg() == 2 && req.ArtifactID == "":
			// The app that reads the file has another working directory.
			abs, err := filepath.Abs(fs.Arg(1))
			if err != nil {
				return true, control.ErrInvalidArg(err.Error())
			}
			req.Path = abs
		default:
			return usage(text)
		}
		var res project.Artifact
		return do(http.MethodPost, route(fs.Arg(0), "artifacts"), req, &res, func() {
			fmt.Fprintf(a.out, "published %s (%q) to %s\n", res.ID, res.Title, res.ProjectID)
		})

	case "write-mode":
		if len(rest) != 1 && len(rest) != 2 {
			return usage("write-mode <project-id> [propose|private]")
		}
		method, in := http.MethodGet, any(nil)
		if len(rest) == 2 {
			method, in = http.MethodPost, control.ProjectWriteMode{Mode: rest[1]}
		}
		var res control.ProjectWriteMode
		return do(method, route(rest[0], "write-mode"), in, &res, func() {
			fmt.Fprintf(a.out, "%s: writes you may not make are kept as: %s\n", res.ProjectID, res.Mode)
		})
	}
	return false, nil
}

func (a *cliApp) printProjectInfo(inf project.Info) error {
	if a.opts.JSON {
		a.emitJSON(inf)
		return nil
	}
	state := "local"
	switch {
	case inf.Published && inf.Stale:
		state = "team project (server unreachable, showing the local copy)"
	case inf.Published:
		state = "team project"
	case inf.EffScope == project.ScopeShared:
		state = "team draft (not published)"
	}
	fmt.Fprintf(a.out, "%s  %s\n", inf.ID, inf.Title)
	fmt.Fprintf(a.out, "  scope:   %s (%s)\n", inf.EffScope, state)
	fmt.Fprintf(a.out, "  role:    %s\n", inf.MyRole)
	if inf.Origin != nil {
		fmt.Fprintf(a.out, "  server:  %s\n", inf.Origin.ServerURL)
		fmt.Fprintf(a.out, "  synced:  seq %d at %s\n", inf.Origin.Seq, inf.Origin.SyncedAt.Local().Format("2006-01-02 15:04"))
		fmt.Fprintf(a.out, "  offline: %v\n", inf.Origin.Pinned)
	}
	if inf.PrefixRev != "" {
		fmt.Fprintf(a.out, "  prefix:  %s\n", inf.PrefixRev)
	}
	for _, m := range inf.Members {
		fmt.Fprintf(a.out, "  member:  @%-16s %-7s %s\n", m.Handle, m.Role, m.DisplayName)
	}
	return nil
}

func (a *cliApp) printProjectMembers(res control.ProjectMembersResponse) error {
	if a.opts.JSON {
		a.emitJSON(res)
		return nil
	}
	for _, m := range res.Members {
		online := ""
		if m.Online {
			online = "  online"
		}
		fmt.Fprintf(a.out, "@%-16s %-7s %s%s\n", m.Handle, m.Role, m.DisplayName, online)
	}
	return nil
}
