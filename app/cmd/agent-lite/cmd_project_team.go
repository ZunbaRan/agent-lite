package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"agentlite/internal/control"
	"agentlite/internal/project"
)

// The Team Project subcommands of `agent-lite project`:
//
//	info <id> | publish <id> | join <id> | leave <id> [--quit]
//	pin <id> | unpin <id> | members <id>
//	member add <id> <user> [--role editor] | member rm <id> <user>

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
