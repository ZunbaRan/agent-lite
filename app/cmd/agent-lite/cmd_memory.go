package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"agentlite/internal/control"
	"agentlite/internal/memory"
)

func (a *cliApp) cmdMemory(args []string) error {
	if len(args) == 0 {
		return control.ErrInvalidArg("usage: agent-lite memory <search|profile|wiki|events|conflicts|resolve|dream|rules> ...")
	}
	switch strings.ToLower(args[0]) {
	case "search":
		fs := newFlagSet("memory search")
		limit := fs.Int("limit", 10, "max hits")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		q := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if q == "" {
			return control.ErrInvalidArg("usage: agent-lite memory search <query>")
		}
		path := control.PathWithQuery("/v1/memory/search", map[string]string{"q": q, "limit": strconv.Itoa(*limit)})
		var res control.MemorySearchResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		for _, h := range res.Hits {
			fmt.Fprintf(a.out, "[%s/%s] %s — %s\n", h.Scope, h.Name, h.Title, h.Snippet)
		}
		for _, wh := range res.Wiki {
			fmt.Fprintf(a.out, "[wiki/%s] %s — %s\n", wh.Slug, wh.Description, wh.Snippet)
		}
		return nil

	case "profile":
		if len(args) == 1 {
			var res control.MemoryProfileResponse
			if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/memory/profile", nil, &res); err != nil {
				return err
			}
			if a.opts.JSON {
				a.emitJSON(res)
				return nil
			}
			fmt.Fprintln(a.out, res.Content)
			return nil
		}
		sub := strings.ToLower(args[1])
		if sub != "set" && sub != "append" {
			return control.ErrInvalidArg("usage: agent-lite memory profile [set|append <text>]")
		}
		content := strings.TrimSpace(strings.Join(args[2:], " "))
		var res control.MemoryProfileResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/memory/profile", control.UpdateProfileRequest{
			Content: content,
			Append:  sub == "append",
		}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "updated profile (%s)\n", res.Path)
		return nil

	case "wiki":
		fs := newFlagSet("memory wiki")
		project := fs.String("project", "", "project slug (defaults to personal wiki)")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		slug := ""
		if fs.NArg() > 0 {
			slug = fs.Arg(0)
		}
		path := control.PathWithQuery("/v1/memory/wiki", map[string]string{"project": *project, "slug": slug})
		var res control.MemoryWikiResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		if res.Page != nil {
			title := res.Page.Frontmatter.Name
			if title == "" {
				title = res.Page.Slug
			}
			fmt.Fprintf(a.out, "# %s (%s)\n%s\n", title, res.Page.Slug, res.Page.Body)
			return nil
		}
		for _, pg := range res.Pages {
			fmt.Fprintf(a.out, "%-24s conflicts=%d  %s\n", pg.Slug, pg.Conflicts, pg.Frontmatter.Name)
		}
		return nil

	case "events":
		var res memory.Summary
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/memory/events", nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		for _, ev := range res.Events {
			fmt.Fprintf(a.out, "[event] %-20s %s\n", ev.Name, ev.Title)
		}
		for _, d := range res.Daily {
			fmt.Fprintf(a.out, "[daily] %-20s %s\n", d.Name, d.Title)
		}
		return nil

	case "conflicts":
		fs := newFlagSet("memory conflicts")
		project := fs.String("project", "", "project slug")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		path := control.PathWithQuery("/v1/memory/conflicts", map[string]string{"project": *project})
		var res control.MemoryConflictsResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		for _, pg := range res.Conflicts {
			fmt.Fprintf(a.out, "%-24s (%d conflicts) %s\n", pg.Slug, pg.Conflicts, pg.Frontmatter.Name)
		}
		return nil

	case "resolve", "resolve-conflict":
		fs := newFlagSet("memory resolve")
		project := fs.String("project", "", "project slug")
		if err := parseFlags(fs, args[1:]); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() < 2 {
			return control.ErrInvalidArg("usage: agent-lite memory resolve [--project <id>] <slug> <resolution>")
		}
		slug := fs.Arg(0)
		resolution := strings.TrimSpace(strings.Join(fs.Args()[1:], " "))
		var res memory.WikiPage
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/memory/resolve-conflict", control.ResolveConflictRequest{
			Slug:       slug,
			Resolution: resolution,
			Project:    *project,
		}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "resolved conflicts on %s (remaining=%d)\n", res.Slug, res.Conflicts)
		return nil

	case "dream":
		action := "propose"
		id := ""
		if len(args) >= 2 {
			action = strings.ToLower(args[1])
		}
		if len(args) >= 3 {
			id = args[2]
		}
		var res control.DreamResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/memory/dream", control.DreamRequest{
			Action: action,
			ID:     id,
		}, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		switch res.Action {
		case "propose":
			if res.Proposal != nil {
				fmt.Fprintf(a.out, "proposal %s: %s\n", res.Proposal.ID, res.Proposal.Summary)
			}
		case "list":
			for _, p := range res.Proposals {
				fmt.Fprintf(a.out, "%-20s %-10s %s\n", p.ID, p.Status, p.Summary)
			}
		case "apply":
			fmt.Fprintf(a.out, "applied proposal (backup=%s)\n", res.BackupPath)
		case "discard":
			fmt.Fprintln(a.out, "discarded proposal")
		}
		return nil

	case "rules":
		if len(args) >= 3 && strings.ToLower(args[1]) == "toggle" {
			var en *bool
			if len(args) >= 4 {
				v := strings.ToLower(args[3]) == "on" || strings.ToLower(args[3]) == "true" || args[3] == "1"
				en = &v
			}
			var item memory.RuleItem
			if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/memory/rules/"+url.PathEscape(args[2])+"/toggle", control.ToggleRequest{Enabled: en}, &item); err != nil {
				return err
			}
			if a.opts.JSON {
				a.emitJSON(item)
				return nil
			}
			fmt.Fprintf(a.out, "rule %s enabled=%v\n", item.Slug, item.Enabled)
			return nil
		}
		var res memory.RulesSnapshot
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/memory/rules", nil, &res); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(res)
			return nil
		}
		fmt.Fprintf(a.out, "[mandatory] %s (locked)\n", res.Mandatory.Title)
		for _, r := range res.Optional {
			state := "off"
			if r.Enabled {
				state = "on"
			}
			fmt.Fprintf(a.out, "[optional]  %-20s %-4s %s\n", r.Slug, state, r.Title)
		}
		fmt.Fprintf(a.out, "[personal]  %s\n", res.Personal.Title)
		return nil

	default:
		return control.ErrInvalidArg("unknown memory subcommand: " + args[0])
	}
}
