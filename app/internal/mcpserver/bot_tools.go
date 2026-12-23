package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/botpool"
	"agentlite/internal/botroom"
	"agentlite/internal/botroster"
)

// BotCallerResolver maps an MCP session ID to the trusted (callerBotID, logicalAddress)
// so models cannot spoof peer Bot identities via tool parameters.
type BotCallerResolver func(sessionID string) (botID, logicalAddr string)

// SetBotService wires the unified Multi-Bot & Group Coordination Service onto StudioMCP.
func (s *Server) SetBotService(svc *botpool.Service, resolver BotCallerResolver) {
	s.botSvc = svc
	s.botCallerResolver = resolver
}

func (s *Server) resolveBotCaller(ctx context.Context) (botID, logicalAddr string) {
	inv := s.invocation(ctx)
	sid := strings.TrimSpace(inv.SessionID)
	if s.botCallerResolver != nil {
		b, addr := s.botCallerResolver(sid)
		if b != "" {
			if addr == "" {
				addr = botroster.FormatForegroundAddr(b)
			}
			return b, addr
		}
	}
	if sid == "" || sid == "main" {
		return botroster.MainBotID, botroster.MainBotID
	}
	if s.botSvc != nil && s.botSvc.Roster != nil {
		if bp, ok := s.botSvc.Roster.Get(sid, true); ok {
			return bp.ID, botroster.FormatForegroundAddr(bp.ID)
		}
	}
	return botroster.MainBotID, botroster.MainBotID
}

// withOriginSession passes on the conversation the tool was called from. Side
// chats and workbenches act as the main Bot, so callerID alone cannot tell.
func (s *Server) withOriginSession(ctx context.Context) context.Context {
	return botpool.WithOriginSession(ctx, s.invocation(ctx).SessionID)
}

// addBotCoordTools mounts all Multi-Bot distributed-context operators and
// turn-frozen capability pack tools onto StudioMCP (ZERO bytes added to CoreMCP,
// strictly preserving CoreMCP <= 11,500 B).
func (s *Server) addBotCoordTools() {
	// 1. list_bots — runtime teammate discovery (dynamic roster never enters SystemPrompt!)
	type listBotsIn struct {
		Query string `json:"query,omitempty" jsonschema:"Optional keyword filter on name, handle, or role."`
	}
	addStudio(s, "list_bots",
		"Discover active specialist Bots in the Multi-Bot network (id, name, @handle, role, model). Private bots are never listed.",
		func(ctx context.Context, in listBotsIn) (*mcp.CallToolResult, any, error) {
			if s.botSvc == nil {
				return fail("multi-bot coordination service is not initialized")
			}
			q := strings.ToLower(strings.TrimSpace(in.Query))
			all := s.botSvc.Roster.List(false) // strictly excludes Private bots
			type botItem struct {
				ID      string `json:"id"`
				Name    string `json:"name"`
				Handle  string `json:"handle"`
				Role    string `json:"role"`
				IsMain  bool   `json:"is_main"`
				Model   string `json:"model,omitempty"`
				Stopped bool   `json:"stopped,omitempty"`
			}
			var items []botItem
			for _, b := range all {
				if q != "" && !strings.Contains(strings.ToLower(b.Name+" "+b.Handle+" "+b.Role), q) {
					continue
				}
				items = append(items, botItem{
					ID:      b.ID,
					Name:    b.Name,
					Handle:  "@" + b.Handle,
					Role:    b.Role,
					IsMain:  b.IsMain,
					Model:   b.Model,
					Stopped: b.Stopped,
				})
			}
			out := map[string]any{"bots": items, "count": len(items)}
			raw, _ := json.Marshal(out)
			return textResult(string(raw), out)
		})

	// 2. message_bot — Call-and-Return result projection (sync wait or async task)
	type messageBotIn struct {
		Target    string `json:"target" jsonschema:"Target Bot ID or @handle."`
		Goal      string `json:"goal" jsonschema:"Clear, self-contained task goal or question for the target Bot."`
		Context   string `json:"context,omitempty" jsonschema:"Optional background context or constraints."`
		SpawnTask *bool  `json:"spawn_task,omitempty" jsonschema:"Run in an isolated task:<workId> session (default true) so specialist main chat stays clean."`
		Wait      *bool  `json:"wait,omitempty" jsonschema:"Create a blocking wait barrier (default true; protected by BFS cycle detection)."`
	}
	addStudio(s, "message_bot",
		"Delegate a goal or question to another specialist Bot (Call-and-Return). Automatically deduplicates repeated goals/claims (#123, GH-45) as revise updates and blocks directed wait cycles.",
		func(ctx context.Context, in messageBotIn) (*mcp.CallToolResult, any, error) {
			if s.botSvc == nil {
				return fail("multi-bot coordination service is not initialized")
			}
			if strings.TrimSpace(in.Target) == "" || strings.TrimSpace(in.Goal) == "" {
				return fail("target and goal are required")
			}
			callerID, callerAddr := s.resolveBotCaller(ctx)
			spawnTask := true
			if in.SpawnTask != nil {
				spawnTask = *in.SpawnTask
			}
			blockingWait := true
			if in.Wait != nil {
				blockingWait = *in.Wait
			}
			res, err := s.botSvc.MessageBot(s.withOriginSession(ctx), callerID, callerAddr, in.Target, in.Goal, in.Context, spawnTask, blockingWait)
			if err != nil {
				return fail("%v", err)
			}
			if blockingWait && s.botSvc.HasLiveWorker() && res.CallID != "" {
				if settled, werr := s.botSvc.WaitCallsSettled(ctx, []string{res.CallID}); werr == nil && len(settled) > 0 {
					out := map[string]any{
						"dispatch":       res,
						"settled":        settled[0],
						"result_summary": settled[0].ResultSummary,
						"result_ref":     settled[0].ResultRef,
					}
					raw, _ := json.Marshal(out)
					return textResult(string(raw), out)
				}
			}
			raw, _ := json.Marshal(res)
			return textResult(string(raw), res)
		})

	// 3. note_bot — Zero-Wake async memory delivery (0 immediate tokens)
	type noteBotIn struct {
		Target string `json:"target" jsonschema:"Target Bot ID or @handle."`
		Note   string `json:"note" jsonschema:"Concise note appended to target Bot's inbox (wake=0, delivered on its next natural turn)."`
	}
	addStudio(s, "note_bot",
		"Deliver a zero-wake asynchronous note to another Bot's inbox (0 immediate tokens; drained on target's next natural preStep).",
		func(ctx context.Context, in noteBotIn) (*mcp.CallToolResult, any, error) {
			if s.botSvc == nil {
				return fail("multi-bot coordination service is not initialized")
			}
			callerID, _ := s.resolveBotCaller(ctx)
			item, err := s.botSvc.NoteBot(ctx, callerID, in.Target, in.Note)
			if err != nil {
				return fail("%v", err)
			}
			raw, _ := json.Marshal(item)
			return textResult(string(raw), item)
		})

	// 4. post_to_group — 3-Way Zero-Echo Room posting (visible vs request)
	type postToGroupIn struct {
		GroupID string   `json:"group_id" jsonschema:"Target Bot group ID or name."`
		Message string   `json:"message" jsonschema:"Message content (or '[PASS]' to abstain silently in everyone mode)."`
		Intent  string   `json:"intent,omitempty" jsonschema:"'visible' (default, 0 wakeups; @Name is UI highlight only) or 'request' (structured call with wait barrier)."`
		Targets []string `json:"targets,omitempty" jsonschema:"Optional target Bot IDs/handles when intent='request'."`
	}
	addStudio(s, "post_to_group",
		"Post to a Multi-Bot group under the 3-Way Zero-Echo Protocol: intent='visible' appends a public statement with 0 wakeups (@Name is UI highlight only); intent='request' dispatches a structured call.",
		func(ctx context.Context, in postToGroupIn) (*mcp.CallToolResult, any, error) {
			if s.botSvc == nil {
				return fail("multi-bot coordination service is not initialized")
			}
			if strings.TrimSpace(in.GroupID) == "" || strings.TrimSpace(in.Message) == "" {
				return fail("group_id and message are required")
			}
			grp, ok := s.botSvc.Rooms.GetGroup(in.GroupID)
			if !ok {
				return fail("group %q not found", in.GroupID)
			}
			callerID, _ := s.resolveBotCaller(ctx)
			intent := strings.ToLower(strings.TrimSpace(in.Intent))
			if intent == "" {
				intent = "visible"
			}
			entry, disp, err := s.botSvc.PostToGroup(s.withOriginSession(ctx), callerID, grp.ID, in.Message, intent, in.Targets)
			if err != nil {
				return fail("%v", err)
			}
			out := map[string]any{"entry": entry, "dispatched": disp}
			raw, _ := json.Marshal(out)
			return textResult(string(raw), out)
		})

	// 5. delegate_work — Fan-out parallel delegation with single-settlement barrier
	type delegateWorkIn struct {
		Targets []string `json:"targets" jsonschema:"Target Bot IDs or @handles for parallel fan-out delegation."`
		Goal    string   `json:"goal" jsonschema:"Shared delegation goal."`
		RoomID  string   `json:"room_id,omitempty" jsonschema:"Optional group ID to record delegation & receipts in room ledger."`
		Wait    *bool    `json:"wait,omitempty" jsonschema:"Arm single-settlement fan-out barrier (default true; wakes caller ONCE when all targets settle)."`
	}
	addStudio(s, "delegate_work",
		"Dispatch parallel fan-out work to one or more Bots (optionally inside a group room) with a single-settlement wake barrier.",
		func(ctx context.Context, in delegateWorkIn) (*mcp.CallToolResult, any, error) {
			if s.botSvc == nil {
				return fail("multi-bot coordination service is not initialized")
			}
			if len(in.Targets) == 0 || strings.TrimSpace(in.Goal) == "" {
				return fail("targets and goal are required")
			}
			callerID, callerAddr := s.resolveBotCaller(ctx)
			blockingWait := true
			if in.Wait != nil {
				blockingWait = *in.Wait
			}
			res, err := s.botSvc.DelegateWork(s.withOriginSession(ctx), callerID, callerAddr, in.RoomID, in.Targets, in.Goal, blockingWait)
			if err != nil {
				return fail("%v", err)
			}
			out := map[string]any{"dispatched": res, "count": len(res)}
			if blockingWait && s.botSvc.HasLiveWorker() {
				var cids []string
				for _, d := range res {
					if d.CallID != "" {
						cids = append(cids, d.CallID)
					}
				}
				if len(cids) > 0 {
					if settled, werr := s.botSvc.WaitCallsSettled(ctx, cids); werr == nil {
						out["settled"] = settled
					}
				}
			}
			raw, _ := json.Marshal(out)
			return textResult(string(raw), out)
		})

	// 6. read_own_chat — FTS5 cross-segment retrieval of caller Bot's own private history
	type readOwnChatIn struct {
		Mode     string `json:"mode,omitempty" jsonschema:"overview | query | browse | around | call_id."`
		Query    string `json:"query,omitempty" jsonschema:"FTS5 search query when mode='query'."`
		PartNum  int    `json:"part_num,omitempty" jsonschema:"Archived segment part number for mode='browse'."`
		CenterID int64  `json:"center_id,omitempty" jsonschema:"Center message ID for mode='around'."`
		CallID   string `json:"call_id,omitempty" jsonschema:"Call ID for mode='call_id'."`
		Limit    int    `json:"limit,omitempty" jsonschema:"Max hits (default 8, max 50)."`
	}
	addStudio(s, "read_own_chat",
		"Search or browse your own private chat archive across all rolled-over historical Segments via SQLite FTS5.",
		func(ctx context.Context, in readOwnChatIn) (*mcp.CallToolResult, any, error) {
			if s.botSvc == nil {
				return fail("multi-bot coordination service is not initialized")
			}
			callerID, _ := s.resolveBotCaller(ctx)
			res, err := s.botSvc.Rooms.ReadOwnChat(botroom.ReadOwnChatRequest{
				CallerBotID: callerID,
				Mode:        in.Mode,
				Query:       in.Query,
				PartNum:     in.PartNum,
				CenterID:    in.CenterID,
				CallID:      in.CallID,
				Limit:       in.Limit,
			})
			if err != nil {
				return fail("%v", err)
			}
			raw, _ := json.Marshal(res)
			return textResult(string(raw), res)
		})

	// 7. read_group_chat — FTS5 retrieval over a group's discussion ledger
	type readGroupChatIn struct {
		GroupID   string `json:"group_id" jsonschema:"Target group ID or name."`
		Mode      string `json:"mode,omitempty" jsonschema:"overview | query | recent | around."`
		Query     string `json:"query,omitempty" jsonschema:"FTS5 search query when mode='query'."`
		AroundSeq int64  `json:"around_seq,omitempty" jsonschema:"Center ledger seq for mode='around'."`
		Limit     int    `json:"limit,omitempty" jsonschema:"Max hits (default 12, max 50)."`
	}
	addStudio(s, "read_group_chat",
		"Search or browse a Multi-Bot group's discussion ledger via SQLite FTS5.",
		func(ctx context.Context, in readGroupChatIn) (*mcp.CallToolResult, any, error) {
			if s.botSvc == nil {
				return fail("multi-bot coordination service is not initialized")
			}
			grp, ok := s.botSvc.Rooms.GetGroup(in.GroupID)
			if !ok {
				return fail("group %q not found", in.GroupID)
			}
			callerID, _ := s.resolveBotCaller(ctx)
			res, err := s.botSvc.Rooms.ReadGroupChat(callerID, botroom.ReadGroupChatRequest{
				GroupID:   grp.ID,
				Mode:      in.Mode,
				Query:     in.Query,
				AroundSeq: in.AroundSeq,
				Limit:     in.Limit,
			})
			if err != nil {
				return fail("%v", err)
			}
			raw, _ := json.Marshal(res)
			return textResult(string(raw), res)
		})

	// 8. use_pack — on-demand Catalog capability loading (15s timeout, 0 mid-turn prefix jitter)
	type usePackIn struct {
		Name string `json:"name" jsonschema:"Capability pack name listed in <feature-packs>."`
	}
	addStudio(s, "use_pack",
		"Activate a 'catalog' capability pack on demand (15s timeout guard) without mutating the current turn's frozen prompt prefix.",
		func(ctx context.Context, in usePackIn) (*mcp.CallToolResult, any, error) {
			if s.botSvc == nil {
				return fail("multi-bot coordination service is not initialized")
			}
			callerID, _ := s.resolveBotCaller(ctx)
			cs, err := s.botSvc.CapabilitySession(callerID)
			if err != nil {
				return fail("%v", err)
			}
			content, err := cs.UsePack(ctx, in.Name)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(content, map[string]any{"pack": in.Name, "loaded": true})
		})

	// 9. drop_pack — deferred turn-end pack unload (pendingDrops, PrefixMutations() == 0)
	type dropPackIn struct {
		Name string `json:"name" jsonschema:"Capability pack name to release at turn end."`
	}
	addStudio(s, "drop_pack",
		"Schedule a capability pack for unload at turn end (queued in pendingDrops so mid-turn PrefixMutations() == 0).",
		func(ctx context.Context, in dropPackIn) (*mcp.CallToolResult, any, error) {
			if s.botSvc == nil {
				return fail("multi-bot coordination service is not initialized")
			}
			callerID, _ := s.resolveBotCaller(ctx)
			cs, err := s.botSvc.CapabilitySession(callerID)
			if err != nil {
				return fail("%v", err)
			}
			deferred, err := cs.DropPack(in.Name)
			if err != nil {
				return fail("%v", err)
			}
			out := map[string]any{"pack": in.Name, "deferred_to_turn_end": deferred}
			raw, _ := json.Marshal(out)
			return textResult(string(raw), out)
		})

	// 10. bot_admin — Main Chief ("main") exclusive team-admin management tool
	type botAdminIn struct {
		Action       string   `json:"action" jsonschema:"create_bot | update_bot | stop_bot | delete_bot | create_group | invite_group | remove_group | set_group_mode."`
		BotID        string   `json:"bot_id,omitempty" jsonschema:"Bot ID or @handle for update/stop/delete/invite/remove."`
		Name         string   `json:"name,omitempty" jsonschema:"Bot or Group display name."`
		Handle       string   `json:"handle,omitempty" jsonschema:"Bot @handle."`
		Role         string   `json:"role,omitempty" jsonschema:"1-line Bot responsibility."`
		SystemPrompt string   `json:"system_prompt,omitempty" jsonschema:"Dedicated Bot instructions."`
		Model        string   `json:"model,omitempty" jsonschema:"Optional model override."`
		WorkDir      string   `json:"work_dir,omitempty" jsonschema:"Optional working directory."`
		GroupID      string   `json:"group_id,omitempty" jsonschema:"Group ID for invite/remove/set_group_mode."`
		Mode         string   `json:"mode,omitempty" jsonschema:"Group mode: admin | everyone."`
		Members      []string `json:"members,omitempty" jsonschema:"Member Bot IDs/handles for create_group."`
	}
	addStudioUI(s, "bot_admin",
		"Chief ('main') exclusive administration tool to create/update/stop/delete specialist Bots and create/manage Multi-Bot groups.",
		func(ctx context.Context, in botAdminIn) (*mcp.CallToolResult, any, error) {
			if s.botSvc == nil {
				return fail("multi-bot coordination service is not initialized")
			}
			callerID, _ := s.resolveBotCaller(ctx)
			caller, ok := s.botSvc.Roster.Get(callerID, true)
			if !ok || !caller.IsMain {
				return fail("permission denied: bot_admin is restricted exclusively to the Main Chief Agent (main)")
			}

			switch strings.ToLower(strings.TrimSpace(in.Action)) {
			case "create_bot":
				bp, err := s.botSvc.Roster.Create(botroster.CreateBotRequest{
					Name:         in.Name,
					Handle:       in.Handle,
					Role:         in.Role,
					SystemPrompt: in.SystemPrompt,
					Model:        in.Model,
					WorkDir:      in.WorkDir,
				})
				if err != nil {
					return fail("%v", err)
				}
				raw, _ := json.Marshal(bp)
				return textResult(string(raw), bp)

			case "update_bot":
				target, ok := s.botSvc.Roster.Get(in.BotID, false)
				if !ok {
					return fail("bot %q not found", in.BotID)
				}
				if target.IsMain && (strings.TrimSpace(in.SystemPrompt) != "" || strings.TrimSpace(in.Role) != "") {
					return fail("%v", botroster.ErrMainPromptProtected)
				}
				var patch botroster.UpdateBotPatch
				if strings.TrimSpace(in.Name) != "" {
					v := in.Name
					patch.Name = &v
				}
				if strings.TrimSpace(in.Handle) != "" {
					v := in.Handle
					patch.Handle = &v
				}
				if strings.TrimSpace(in.Role) != "" {
					v := in.Role
					patch.Role = &v
				}
				if strings.TrimSpace(in.SystemPrompt) != "" {
					v := in.SystemPrompt
					patch.SystemPrompt = &v
				}
				if strings.TrimSpace(in.Model) != "" {
					v := in.Model
					patch.Model = &v
				}
				if strings.TrimSpace(in.WorkDir) != "" {
					v := in.WorkDir
					patch.WorkDir = &v
				}
				bp, err := s.botSvc.Roster.Update(target.ID, patch)
				if err != nil {
					return fail("%v", err)
				}
				s.botSvc.InvalidateCapabilitySession(target.ID)
				raw, _ := json.Marshal(bp)
				return textResult(string(raw), bp)

			case "stop_bot":
				target, ok := s.botSvc.Roster.Get(in.BotID, false)
				if !ok {
					return fail("bot %q not found", in.BotID)
				}
				bp, err := s.botSvc.Roster.Stop(target.ID)
				if err != nil {
					return fail("%v", err)
				}
				raw, _ := json.Marshal(bp)
				return textResult(string(raw), bp)

			case "delete_bot":
				target, ok := s.botSvc.Roster.Get(in.BotID, false)
				if !ok {
					return fail("bot %q not found", in.BotID)
				}
				if err := s.botSvc.Roster.Delete(target.ID); err != nil {
					return fail("%v", err)
				}
				return textResult(fmt.Sprintf("deleted bot %s", target.ID), map[string]any{"deleted": target.ID})

			case "create_group":
				grp, err := s.botSvc.Rooms.CreateGroup(botroom.CreateGroupRequest{
					Name:       in.Name,
					Mode:       botroom.ParseRoomMode(in.Mode),
					AdminBotID: botroster.MainBotID,
					MemberIDs:  in.Members,
				})
				if err != nil {
					return fail("%v", err)
				}
				raw, _ := json.Marshal(grp)
				return textResult(string(raw), grp)

			case "invite_group":
				grp, err := s.botSvc.Rooms.InviteMember(in.GroupID, in.BotID)
				if err != nil {
					return fail("%v", err)
				}
				raw, _ := json.Marshal(grp)
				return textResult(string(raw), grp)

			case "remove_group":
				grp, err := s.botSvc.Rooms.RemoveMember(in.GroupID, in.BotID)
				if err != nil {
					return fail("%v", err)
				}
				raw, _ := json.Marshal(grp)
				return textResult(string(raw), grp)

			case "set_group_mode":
				grp, err := s.botSvc.Rooms.SetGroupMode(in.GroupID, botroom.ParseRoomMode(in.Mode))
				if err != nil {
					return fail("%v", err)
				}
				raw, _ := json.Marshal(grp)
				return textResult(string(raw), grp)

			default:
				return fail("unknown bot_admin action %q", in.Action)
			}
		})
}
