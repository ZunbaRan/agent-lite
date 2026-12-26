package mcpserver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/project"
)

// ==================== CLAUDE PROJECT ORCHESTRATOR TOOLS ====================
//
// Exposes Project Coordinator -> Task Sub-Thread orchestration on StudioMCP
// (deferred exposure via tool_search("project_thread"), adding 0 bytes to CoreMCP):
//   - spawn         : create and dispatch an independent task sub-thread ("cloud" or "local")
//   - send          : follow-up / approve / steer an existing project sub-thread
//   - list          : list project sub-threads grouped by waiting / working / idle / resolved
//   - read          : inspect recent transcript and status of a sub-thread
//   - set_status    : mark a thread as waiting (with wait_reason), idle, resolved, or snoozed
//   - memory_append : write durable lessons to the project's Auto-Memory (MEMORY.md)
//   - work_list     : show the project's claim board
//   - work_claim    : claim a work item (creating it when needed) before starting on it
//   - work_release  : end a claim, leaving the item open, in_review or done

type ProjectThreadSpawnRequest struct {
	CallerSessionID string `json:"caller_session_id,omitempty"`
	ProjectID       string `json:"project_id,omitempty"`
	Title           string `json:"title"`
	Prompt          string `json:"prompt"`
	Target          string `json:"target,omitempty"`   // "auto" | "cloud" | "local"
	WorkDir         string `json:"work_dir,omitempty"` // optional local folder override
}

type ProjectThreadSendRequest struct {
	CallerSessionID string `json:"caller_session_id,omitempty"`
	ProjectID       string `json:"project_id,omitempty"`
	SessionID       string `json:"session_id"`
	Prompt          string `json:"prompt"`
}

type ProjectThreadStatusRequest struct {
	CallerSessionID string `json:"caller_session_id,omitempty"`
	ProjectID       string `json:"project_id,omitempty"`
	SessionID       string `json:"session_id"`
	Status          string `json:"status,omitempty"`      // "waiting" | "idle" | "resolved"
	WaitReason      string `json:"wait_reason,omitempty"` // 1-line summary when status == "waiting"
	SnoozeMinutes   int    `json:"snooze_minutes,omitempty"`
}

type ProjectThreadItem struct {
	SessionID       string `json:"session_id"`
	ProjectID       string `json:"project_id"`
	Title           string `json:"title"`
	Status          string `json:"status"` // "waiting" | "working" | "idle" | "resolved"
	Target          string `json:"target"` // "cloud" | "local"
	WorkDir         string `json:"work_dir,omitempty"`
	WaitReason      string `json:"wait_reason,omitempty"`
	LastSummary     string `json:"last_summary,omitempty"`
	QueuedForDevice string `json:"queued_for_device,omitempty"`
	SnoozeUntil     string `json:"snooze_until,omitempty"`
	MsgCount        int    `json:"msg_count"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

type ProjectThreadListResult struct {
	ProjectID string              `json:"project_id"`
	Waiting   []ProjectThreadItem `json:"waiting_on_you"`
	Working   []ProjectThreadItem `json:"working"`
	Idle      []ProjectThreadItem `json:"idle"`
	Resolved  []ProjectThreadItem `json:"resolved,omitempty"`
}

// ProjectWorkRequest claims or releases an item of a project's claim board.
type ProjectWorkRequest struct {
	CallerSessionID string   `json:"caller_session_id,omitempty"`
	ProjectID       string   `json:"project_id,omitempty"`
	ItemID          string   `json:"item_id,omitempty"`
	Title           string   `json:"title,omitempty"`
	ThreadID        string   `json:"thread_id,omitempty"`     // the thread that does the work
	Touches         []string `json:"touches,omitempty"`       // paths or globs the work changes
	LeaseMinutes    int      `json:"lease_minutes,omitempty"` // 0 = the default lease
	NextStatus      string   `json:"next_status,omitempty"`   // release: "open" | "in_review" | "done"
}

type ProjectWorkList struct {
	ProjectID string             `json:"project_id"`
	Items     []project.WorkItem `json:"items"`
}

// ProjectThreadController is implemented by Shell to power Claude Project
// Main Chat (Coordinator) -> Sub-Thread orchestration.
type ProjectThreadController interface {
	SpawnProjectThread(ctx context.Context, req ProjectThreadSpawnRequest) (ProjectThreadItem, error)
	SendProjectThreadMessage(ctx context.Context, req ProjectThreadSendRequest) (ProjectThreadItem, error)
	ListProjectThreads(ctx context.Context, callerSessionID, projectID string, includeResolved bool) (ProjectThreadListResult, error)
	ReadProjectThread(ctx context.Context, callerSessionID, sessionID string, limit int) (ChatSessionReadResult, error)
	SetProjectThreadStatus(ctx context.Context, req ProjectThreadStatusRequest) (ProjectThreadItem, error)
	AppendProjectMemoryNote(ctx context.Context, callerSessionID, projectID, note string) (string, error)
	ListProjectWork(ctx context.Context, callerSessionID, projectID string) (ProjectWorkList, error)
	ClaimProjectWork(ctx context.Context, req ProjectWorkRequest) (project.ClaimResult, error)
	ReleaseProjectWork(ctx context.Context, req ProjectWorkRequest) (project.WorkItem, error)
}

// SetProjectThreadController binds the live Shell Claude Project orchestrator.
func (s *Server) SetProjectThreadController(ctrl ProjectThreadController) {
	s.projThreadCtrl = ctrl
}

func (s *Server) addProjectThreadTools() {
	type projectThreadIn struct {
		Action          string `json:"action" jsonschema:"Operation: spawn | send | list | read | set_status | memory_append | work_list | work_claim | work_release."`
		CallerSessionID string `json:"caller_session_id,omitempty" jsonschema:"Internal caller session ID (auto-filled by host)."`
		ProjectID       string `json:"project_id,omitempty" jsonschema:"Optional project slug (auto-resolved from Coordinator session when omitted)."`
		SessionID       string `json:"session_id,omitempty" jsonschema:"Target sub-thread session_id for send / read / set_status. For work_claim / work_release: the thread that does the work (default: the caller)."`
		Title           string `json:"title,omitempty" jsonschema:"Short task title for action=spawn, or the work item's title for work_claim."`
		Prompt          string `json:"prompt,omitempty" jsonschema:"Self-contained task brief (spawn), follow-up reply (send), or durable lesson (memory_append)."`
		Target          string `json:"target,omitempty" jsonschema:"Execution target for spawn: auto (default) | cloud (server environment) | local (user Mac computer; refused for Team Projects)."`
		WorkDir         string `json:"work_dir,omitempty" jsonschema:"Optional local folder path when target=local."`
		Status          string `json:"status,omitempty" jsonschema:"New status for set_status: waiting (Waiting on you) | idle | resolved. For work_release: open (default) | in_review | done."`
		WaitReason      string `json:"wait_reason,omitempty" jsonschema:"1-line approval/question prompt shown under Waiting on you."`
		SnoozeMinutes   int    `json:"snooze_minutes,omitempty" jsonschema:"Optional snooze reminder duration in minutes for set_status."`
		IncludeResolved bool   `json:"include_resolved,omitempty" jsonschema:"Include resolved threads in action=list."`
		Limit           int    `json:"limit,omitempty" jsonschema:"Max messages to return for action=read (default 20)."`

		ItemID       string   `json:"item_id,omitempty" jsonschema:"Work item ID for work_claim / work_release, e.g. WI-1. A claim with only a title creates a new item."`
		Touches      []string `json:"touches,omitempty" jsonschema:"Project paths or globs the claimed work will change; overlaps with other active claims are reported."`
		LeaseMinutes int      `json:"lease_minutes,omitempty" jsonschema:"How long a claim holds before others may take it (default 120). Claim again to renew."`
	}

	addStudio(s, "project_thread",
		"Claude Project Coordinator tool: orchestrate independent task sub-threads inside a Project (Main Chat -> Threads). Actions: spawn (start an independent cloud or local task thread and report back when ready or waiting on user), send (reply/approve/revise in a sub-thread), list (grouped into waiting_on_you / working / idle), read (inspect sub-thread messages), set_status (mark waiting/idle/resolved or snooze), memory_append (record durable project lessons into MEMORY.md), work_list (the project's claim board), work_claim (claim a work item before starting on it; a conflict names who holds it), work_release (end a claim as open, in_review or done).",
		func(ctx context.Context, in projectThreadIn) (*mcp.CallToolResult, any, error) {
			if s.projThreadCtrl == nil {
				return fail("project_thread controller is not available in this runtime")
			}
			caller := strings.TrimSpace(in.CallerSessionID)
			projID := strings.TrimSpace(in.ProjectID)
			switch strings.ToLower(strings.TrimSpace(in.Action)) {
			case "spawn", "create":
				if strings.TrimSpace(in.Prompt) == "" {
					return fail("prompt is required for action=spawn")
				}
				item, err := s.projThreadCtrl.SpawnProjectThread(ctx, ProjectThreadSpawnRequest{
					CallerSessionID: caller,
					ProjectID:       projID,
					Title:           strings.TrimSpace(in.Title),
					Prompt:          strings.TrimSpace(in.Prompt),
					Target:          strings.TrimSpace(in.Target),
					WorkDir:         strings.TrimSpace(in.WorkDir),
				})
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(item)
				return textResult(string(b), item)

			case "send", "message", "reply":
				if strings.TrimSpace(in.SessionID) == "" || strings.TrimSpace(in.Prompt) == "" {
					return fail("session_id and prompt are required for action=send")
				}
				item, err := s.projThreadCtrl.SendProjectThreadMessage(ctx, ProjectThreadSendRequest{
					CallerSessionID: caller,
					ProjectID:       projID,
					SessionID:       strings.TrimSpace(in.SessionID),
					Prompt:          strings.TrimSpace(in.Prompt),
				})
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(item)
				return textResult(string(b), item)

			case "list", "ls":
				res, err := s.projThreadCtrl.ListProjectThreads(ctx, caller, projID, in.IncludeResolved)
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(res)
				return textResult(string(b), res)

			case "read", "get":
				if strings.TrimSpace(in.SessionID) == "" {
					return fail("session_id is required for action=read")
				}
				limit := in.Limit
				if limit <= 0 {
					limit = 20
				}
				res, err := s.projThreadCtrl.ReadProjectThread(ctx, caller, strings.TrimSpace(in.SessionID), limit)
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(res)
				return textResult(string(b), res)

			case "set_status", "resolve", "snooze":
				if strings.TrimSpace(in.SessionID) == "" {
					return fail("session_id is required for action=set_status")
				}
				status := strings.TrimSpace(in.Status)
				if strings.EqualFold(in.Action, "resolve") && status == "" {
					status = "resolved"
				}
				item, err := s.projThreadCtrl.SetProjectThreadStatus(ctx, ProjectThreadStatusRequest{
					CallerSessionID: caller,
					ProjectID:       projID,
					SessionID:       strings.TrimSpace(in.SessionID),
					Status:          status,
					WaitReason:      strings.TrimSpace(in.WaitReason),
					SnoozeMinutes:   in.SnoozeMinutes,
				})
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(item)
				return textResult(string(b), item)

			case "memory_append", "memory":
				if strings.TrimSpace(in.Prompt) == "" {
					return fail("prompt (lesson note) is required for action=memory_append")
				}
				msg, err := s.projThreadCtrl.AppendProjectMemoryNote(ctx, caller, projID, strings.TrimSpace(in.Prompt))
				if err != nil {
					return fail("%v", err)
				}
				payload := map[string]any{"ok": true, "message": msg}
				b, _ := json.Marshal(payload)
				return textResult(string(b), payload)

			case "work_list":
				res, err := s.projThreadCtrl.ListProjectWork(ctx, caller, projID)
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(res)
				return textResult(string(b), res)

			case "work_claim", "work_release":
				req := ProjectWorkRequest{
					CallerSessionID: caller,
					ProjectID:       projID,
					ItemID:          strings.TrimSpace(in.ItemID),
					Title:           strings.TrimSpace(in.Title),
					ThreadID:        strings.TrimSpace(in.SessionID),
					Touches:         in.Touches,
					LeaseMinutes:    in.LeaseMinutes,
					NextStatus:      strings.TrimSpace(in.Status),
				}
				if req.ThreadID == "" {
					req.ThreadID = caller
				}
				if strings.EqualFold(strings.TrimSpace(in.Action), "work_release") {
					if req.ItemID == "" {
						return fail("item_id is required for action=work_release")
					}
					item, err := s.projThreadCtrl.ReleaseProjectWork(ctx, req)
					if err != nil {
						return fail("%v", err)
					}
					b, _ := json.Marshal(item)
					return textResult(string(b), item)
				}
				if req.ItemID == "" && req.Title == "" {
					return fail("item_id or title is required for action=work_claim")
				}
				res, err := s.projThreadCtrl.ClaimProjectWork(ctx, req)
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(res)
				return textResult(string(b), res)

			default:
				return fail("unknown action %q (use spawn|send|list|read|set_status|memory_append|work_list|work_claim|work_release)", in.Action)
			}
		})
}
