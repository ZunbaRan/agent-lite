package main

import (
	"fmt"
	"net/http"
	"strings"

	"agentlite/internal/botcoord"
	"agentlite/internal/botroom"
	"agentlite/internal/botroster"
	"agentlite/internal/control"
)

func (a *cliApp) cmdIdentity(args []string) error {
	sub := "get"
	rest := args
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
		rest = args[1:]
	}
	switch sub {
	case "get", "show":
		var resp control.IdentityResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/identity", nil, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		src := "custom"
		if resp.UsingMachine {
			src = "machine-default"
		}
		fmt.Fprintf(a.out, "Chief Agent: %s (%s, machine=%s)\n", resp.EffectiveName, src, resp.MachineName)
		return nil

	case "set":
		clearFlag := false
		var nameParts []string
		for _, tok := range rest {
			if tok == "--clear" || tok == "--machine" || tok == "--reset" {
				clearFlag = true
			} else {
				nameParts = append(nameParts, tok)
			}
		}
		name := strings.TrimSpace(strings.Join(nameParts, " "))
		if !clearFlag && name == "" {
			return control.ErrInvalidArg("usage: agent-lite identity set <name> | --clear")
		}
		var resp control.IdentityResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/identity", control.SetIdentityRequest{
			Name:  name,
			Clear: clearFlag,
		}, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		fmt.Fprintf(a.out, "Updated Chief Agent identity -> %s\n", resp.EffectiveName)
		return nil

	default:
		return control.ErrInvalidArg("usage: agent-lite identity [get|set <name>|--clear]")
	}
}

func (a *cliApp) cmdBot(args []string) error {
	sub := "list"
	rest := args
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
		rest = args[1:]
	}
	switch sub {
	case "list", "ls":
		var resp control.BotsListResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/bots", nil, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		for _, b := range resp.Bots {
			tag := ""
			if b.IsMain {
				tag = " [Chief]"
			} else if b.Private {
				tag = " [Private]"
			}
			if b.Stopped {
				tag += " [Stopped]"
			}
			fmt.Fprintf(a.out, "%s\t@%s\t%s%s\t%s\n", b.ID, b.Handle, b.Name, tag, b.Role)
		}
		return nil

	case "create", "add":
		var req control.BotCreateRequest
		req.MCPStates = map[string]botroster.CapabilityState{}
		req.SkillStates = map[string]botroster.CapabilityState{}
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--name":
				if i+1 < len(rest) {
					i++
					req.Name = rest[i]
				}
			case "--handle":
				if i+1 < len(rest) {
					i++
					req.Handle = rest[i]
				}
			case "--role":
				if i+1 < len(rest) {
					i++
					req.Role = rest[i]
				}
			case "--prompt", "--system-prompt":
				if i+1 < len(rest) {
					i++
					req.SystemPrompt = rest[i]
				}
			case "--model":
				if i+1 < len(rest) {
					i++
					req.Model = rest[i]
				}
			case "--thinking":
				if i+1 < len(rest) {
					i++
					req.Thinking = rest[i]
				}
			case "--workdir", "--cwd":
				if i+1 < len(rest) {
					i++
					req.WorkDir = rest[i]
				}
			case "--private":
				req.Private = true
			case "--mcp":
				if i+1 < len(rest) {
					i++
					if k, v, ok := strings.Cut(rest[i], "="); ok {
						req.MCPStates[k] = botroster.ParseCapabilityState(v)
					}
				}
			case "--skill":
				if i+1 < len(rest) {
					i++
					if k, v, ok := strings.Cut(rest[i], "="); ok {
						req.SkillStates[k] = botroster.ParseCapabilityState(v)
					}
				}
			default:
				if !strings.HasPrefix(rest[i], "-") && req.Name == "" {
					req.Name = rest[i]
				}
			}
		}
		if strings.TrimSpace(req.Name) == "" {
			return control.ErrInvalidArg("usage: agent-lite bot create <name> [--handle h] [--role r] [--prompt p] [--model m] [--workdir d] [--private]")
		}
		var bp botroster.BotProfile
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/bots", req, &bp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(bp)
			return nil
		}
		fmt.Fprintf(a.out, "Created bot %s (%s @%s)\n", bp.ID, bp.Name, bp.Handle)
		return nil

	case "update", "set":
		if len(rest) == 0 {
			return control.ErrInvalidArg("usage: agent-lite bot update <id|@handle> [--name n] [--handle h] [--role r] [--prompt p] [--model m] [--workdir d] [--private=true|false]")
		}
		req := control.BotUpdateRequest{
			ID:          rest[0],
			MCPStates:   map[string]botroster.CapabilityState{},
			SkillStates: map[string]botroster.CapabilityState{},
		}
		for i := 1; i < len(rest); i++ {
			switch {
			case rest[i] == "--name" && i+1 < len(rest):
				i++
				v := rest[i]
				req.Name = &v
			case rest[i] == "--handle" && i+1 < len(rest):
				i++
				v := rest[i]
				req.Handle = &v
			case rest[i] == "--role" && i+1 < len(rest):
				i++
				v := rest[i]
				req.Role = &v
			case (rest[i] == "--prompt" || rest[i] == "--system-prompt") && i+1 < len(rest):
				i++
				v := rest[i]
				req.SystemPrompt = &v
			case rest[i] == "--model" && i+1 < len(rest):
				i++
				v := rest[i]
				req.Model = &v
			case rest[i] == "--thinking" && i+1 < len(rest):
				i++
				v := rest[i]
				req.Thinking = &v
			case (rest[i] == "--workdir" || rest[i] == "--cwd") && i+1 < len(rest):
				i++
				v := rest[i]
				req.WorkDir = &v
			case rest[i] == "--private":
				v := true
				req.Private = &v
			case strings.HasPrefix(rest[i], "--private="):
				v := strings.TrimPrefix(rest[i], "--private=") == "true"
				req.Private = &v
			case rest[i] == "--mcp" && i+1 < len(rest):
				i++
				if k, v, ok := strings.Cut(rest[i], "="); ok {
					req.MCPStates[k] = botroster.ParseCapabilityState(v)
				}
			case rest[i] == "--skill" && i+1 < len(rest):
				i++
				if k, v, ok := strings.Cut(rest[i], "="); ok {
					req.SkillStates[k] = botroster.ParseCapabilityState(v)
				}
			}
		}
		var bp botroster.BotProfile
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/bots/update", req, &bp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(bp)
			return nil
		}
		fmt.Fprintf(a.out, "Updated bot %s (%s @%s)\n", bp.ID, bp.Name, bp.Handle)
		return nil

	case "stop":
		if len(rest) == 0 {
			return control.ErrInvalidArg("usage: agent-lite bot stop <id|@handle>")
		}
		var bp botroster.BotProfile
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/bots/stop", control.BotActionRequest{ID: rest[0]}, &bp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(bp)
			return nil
		}
		fmt.Fprintf(a.out, "Stopped bot %s (%s)\n", bp.ID, bp.Name)
		return nil

	case "delete", "rm":
		if len(rest) == 0 {
			return control.ErrInvalidArg("usage: agent-lite bot delete <id|@handle>")
		}
		var resp control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/bots/delete", control.BotActionRequest{ID: rest[0]}, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		fmt.Fprintf(a.out, "Deleted bot %s\n", resp.ID)
		return nil

	default:
		return control.ErrInvalidArg("usage: agent-lite bot [list|create|update|stop|delete]")
	}
}

func (a *cliApp) cmdGroup(args []string) error {
	sub := "list"
	rest := args
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
		rest = args[1:]
	}
	switch sub {
	case "list", "ls":
		var resp control.GroupsListResponse
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/groups", nil, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		for _, g := range resp.Groups {
			fmt.Fprintf(a.out, "%s\t%s\tmode=%s\tmembers=%s\tseq=%d\n",
				g.ID, g.Name, g.Mode, strings.Join(g.MemberIDs, ","), g.LatestSeq)
		}
		return nil

	case "create", "add":
		var req control.GroupCreateRequest
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--name":
				if i+1 < len(rest) {
					i++
					req.Name = rest[i]
				}
			case "--mode":
				if i+1 < len(rest) {
					i++
					req.Mode = rest[i]
				}
			case "--admin":
				if i+1 < len(rest) {
					i++
					req.AdminBotID = rest[i]
				}
			case "--members", "--member":
				if i+1 < len(rest) {
					i++
					for _, m := range strings.Split(rest[i], ",") {
						if strings.TrimSpace(m) != "" {
							req.Members = append(req.Members, strings.TrimSpace(m))
						}
					}
				}
			default:
				if !strings.HasPrefix(rest[i], "-") && req.Name == "" {
					req.Name = rest[i]
				}
			}
		}
		if strings.TrimSpace(req.Name) == "" {
			return control.ErrInvalidArg("usage: agent-lite group create <name> [--mode admin|everyone] [--members main,@bot1]")
		}
		var grp botroom.GroupProfile
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/groups", req, &grp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(grp)
			return nil
		}
		fmt.Fprintf(a.out, "Created group %s (%s, mode=%s, members=%v)\n", grp.ID, grp.Name, grp.Mode, grp.MemberIDs)
		return nil

	case "invite":
		if len(rest) < 2 {
			return control.ErrInvalidArg("usage: agent-lite group invite <group_id> <bot_id|@handle>")
		}
		var grp botroom.GroupProfile
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/groups/invite", control.GroupMemberRequest{
			GroupID: rest[0],
			BotID:   rest[1],
		}, &grp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(grp)
			return nil
		}
		fmt.Fprintf(a.out, "Invited %s -> group %s (members=%v)\n", rest[1], grp.ID, grp.MemberIDs)
		return nil

	case "remove", "kick":
		if len(rest) < 2 {
			return control.ErrInvalidArg("usage: agent-lite group remove <group_id> <bot_id|@handle>")
		}
		var grp botroom.GroupProfile
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/groups/remove", control.GroupMemberRequest{
			GroupID: rest[0],
			BotID:   rest[1],
		}, &grp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(grp)
			return nil
		}
		fmt.Fprintf(a.out, "Removed %s from group %s (members=%v)\n", rest[1], grp.ID, grp.MemberIDs)
		return nil

	case "post", "send":
		if len(rest) < 2 {
			return control.ErrInvalidArg("usage: agent-lite group post <group_id> <message> [--from user|botId] [--intent visible|request]")
		}
		req := control.GroupPostRequest{GroupID: rest[0]}
		var msgParts []string
		for i := 1; i < len(rest); i++ {
			switch rest[i] {
			case "--from":
				if i+1 < len(rest) {
					i++
					req.SenderID = rest[i]
				}
			case "--intent":
				if i+1 < len(rest) {
					i++
					req.Intent = rest[i]
				}
			default:
				msgParts = append(msgParts, rest[i])
			}
		}
		req.Message = strings.TrimSpace(strings.Join(msgParts, " "))
		if req.Message == "" {
			return control.ErrInvalidArg("group post requires non-empty message")
		}
		var resp control.GroupPostResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/groups/post", req, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		fmt.Fprintf(a.out, "Posted #%d (%s) to %s (wake_targets=%v)\n",
			resp.Entry.Seq, resp.Entry.Kind, resp.Entry.RoomID, resp.Entry.WakeTargets)
		return nil

	default:
		return control.ErrInvalidArg("usage: agent-lite group [list|create|invite|remove|post]")
	}
}

func (a *cliApp) cmdCoord(args []string) error {
	sub := "status"
	rest := args
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
		rest = args[1:]
	}
	switch sub {
	case "status":
		var snap botcoord.StatusSnapshot
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/coord/status", nil, &snap); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(snap)
			return nil
		}
		fmt.Fprintf(a.out, "Coord: active_works=%d open_calls=%d open_waits=%d paused=%d ready=%d\n",
			snap.ActiveWorks, snap.OpenCalls, snap.OpenWaits, snap.PausedWorks, snap.ReadyCount)
		return nil

	case "waits":
		botID := ""
		if len(rest) > 0 {
			botID = strings.TrimSpace(rest[0])
		}
		var resp control.CoordWaitsResponse
		path := control.PathWithQuery("/v1/coord/waits", map[string]string{"bot_id": botID})
		if _, err := a.client.Do(a.ctx, http.MethodGet, path, nil, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		for _, w := range resp.Waits {
			fmt.Fprintf(a.out, "%s\twork=%s\tkind=%s\ttarget=%s\trequired=%v\n",
				w.WaitID, w.WorkID, w.Kind, w.TargetID, w.Required)
		}
		return nil

	case "resume":
		if len(rest) == 0 {
			return control.ErrInvalidArg("usage: agent-lite coord resume <work_id>")
		}
		var wk botcoord.WorkRecord
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/coord/resume", control.CoordWorkActionRequest{WorkID: rest[0]}, &wk); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(wk)
			return nil
		}
		fmt.Fprintf(a.out, "Resumed work %s (status=%s)\n", wk.WorkID, wk.Status)
		return nil

	case "stop":
		if len(rest) == 0 {
			return control.ErrInvalidArg("usage: agent-lite coord stop <work_id> | --bot <bot_id>")
		}
		var req control.CoordWorkActionRequest
		if rest[0] == "--bot" && len(rest) >= 2 {
			req.BotID = rest[1]
		} else {
			req.WorkID = rest[0]
		}
		var resp control.DeleteResponse
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/coord/stop", req, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		fmt.Fprintf(a.out, "Stopped coordination target %s\n", resp.ID)
		return nil

	default:
		return control.ErrInvalidArg("usage: agent-lite coord [status|waits|resume|stop]")
	}
}
