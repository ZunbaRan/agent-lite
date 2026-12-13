package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ==================== INDEPENDENT CHILD SESSION TOOLS (QODER-STYLE) ====================
//
// Exposes persistent Parent -> Child delegated conversation threads that appear
// in the sidebar tree under their parent session ("└ <child title>"), support
// follow-up messaging with preserved context, batch waiting (up to 8 sessions),
// supervision callbacks ([监督回调]), and clean stop/read inspection.

type CreateChatSessionRequest struct {
	CallerSessionID string `json:"caller_session_id,omitempty"`
	Title           string `json:"title"`
	Prompt          string `json:"prompt"`
	Kind            string `json:"kind,omitempty"`          // "side" | "workbench"
	WorkDir         string `json:"work_dir,omitempty"`
	Project         string `json:"project,omitempty"`
	Model           string `json:"model,omitempty"`
	Thinking        string `json:"thinking,omitempty"`
	CallbackMode    string `json:"callback_mode,omitempty"` // "supervise" (default) | "none"
}

type SendChatSessionMessageRequest struct {
	CallerSessionID string `json:"caller_session_id,omitempty"`
	SessionID       string `json:"session_id"`
	Prompt          string `json:"prompt"`
	CallbackMode    string `json:"callback_mode,omitempty"` // "supervise" | "none" (keeps existing if empty)
}

type SendChatSessionMessageResult struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	State     string `json:"state"` // "running" | "ready"
	Queued    bool   `json:"queued"`
}

type ChatSessionMessage struct {
	ID          int    `json:"id"`
	Role        string `json:"role"` // "user" | "assistant" | "notice"
	Text        string `json:"text"`
	Done        bool   `json:"done"`
	Provisional bool   `json:"provisional,omitempty"`
}

type ChatSessionInfo struct {
	SessionID    string `json:"session_id"`
	ParentID     string `json:"parent_id,omitempty"`
	RelationKind string `json:"relation_kind,omitempty"` // "" | "delegated" | "fork" | "side_task"
	Kind         string `json:"kind"`                    // "main" | "side" | "workbench"
	Title        string `json:"title"`
	State        string `json:"state"` // "running" | "ready"
	CallbackMode string `json:"callback_mode,omitempty"`
	WorkDir      string `json:"work_dir,omitempty"`
	Model        string `json:"model,omitempty"`
	MsgCount     int    `json:"msg_count"`
	Unread       bool   `json:"unread,omitempty"`
	LastReply    string `json:"last_reply,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
}

type ChatSessionReadResult struct {
	ChatSessionInfo
	Messages []ChatSessionMessage `json:"messages"`
}

type WaitChatSessionsResult struct {
	TimedOut bool              `json:"timed_out"`
	Sessions []ChatSessionInfo `json:"sessions"`
}

// ChatSessionController is implemented by Shell to power Parent -> Child
// independent delegated sessions.
type ChatSessionController interface {
	CreateDelegatedChatSession(ctx context.Context, req CreateChatSessionRequest) (ChatSessionInfo, error)
	SendMessageToChatSession(ctx context.Context, req SendChatSessionMessageRequest) (SendChatSessionMessageResult, error)
	ReadChatSession(ctx context.Context, sessionID string, limit int) (ChatSessionReadResult, error)
	ListChatSessions(ctx context.Context, parentID string, limit int) ([]ChatSessionInfo, error)
	WaitChatSessions(ctx context.Context, sessionIDs []string, timeout time.Duration, mode string) (WaitChatSessionsResult, error)
	StopChatSession(ctx context.Context, sessionID string) (ChatSessionInfo, error)
}

// SetChatSessionController wires the live Shell session tree controller.
func (s *Server) SetChatSessionController(ctrl ChatSessionController) {
	s.chatSessionCtrl = ctrl
}

func (s *Server) addChatSessionTools() {
	// Unified deferred tool on StudioMCP (loaded on demand via tool_search("chat_session"))
	// keeping CoreMCP strictly under the 11.5KB token budget while providing full
	// Qoder-style Parent -> Child independent session orchestration:
	//   action = "create" | "send" | "read" | "list" | "wait" | "stop"
	type chatSessionIn struct {
		Action          string   `json:"action" jsonschema:"Operation: create | send | read | list | wait | stop."`
		CallerSessionID string   `json:"caller_session_id,omitempty" jsonschema:"Internal caller session ID (auto-filled by host)."`
		SessionID       string   `json:"session_id,omitempty" jsonschema:"Target session ID for send/read/stop."`
		ParentID        string   `json:"parent_id,omitempty" jsonschema:"Optional parent filter for list."`
		Title           string   `json:"title,omitempty" jsonschema:"Short sidebar title for create."`
		Prompt          string   `json:"prompt,omitempty" jsonschema:"Self-contained task prompt (create) or follow-up message (send)."`
		Kind            string   `json:"kind,omitempty" jsonschema:"workbench (workspace child session; parent-child threads are workspace-only)."`
		WorkDir         string   `json:"work_dir,omitempty" jsonschema:"Optional working directory (for create)."`
		Project         string   `json:"project,omitempty" jsonschema:"Optional project slug to mount (for create)."`
		Model           string   `json:"model,omitempty" jsonschema:"Optional model override (for create)."`
		Thinking        string   `json:"thinking,omitempty" jsonschema:"Optional thinking depth override (for create)."`
		CallbackMode    string   `json:"callback_mode,omitempty" jsonschema:"supervise (default, sends [监督回调] to parent on finish) or none."`
		SessionIDs      []string `json:"session_ids,omitempty" jsonschema:"Up to 8 session IDs to wait for (action=wait)."`
		TimeoutSec      int      `json:"timeout_sec,omitempty" jsonschema:"Wait timeout in seconds (default 60, max 300)."`
		Mode            string   `json:"mode,omitempty" jsonschema:"Wait mode: all (default) or any."`
		Limit           int      `json:"limit,omitempty" jsonschema:"Max messages/sessions for read/list (default 20)."`
	}
	addStudio(s, "chat_session",
		"Manage persistent independent child sessions in Workbench/workspace mode ONLY (独立子会话 / 父子线程, NOT available in Bot/Personal Chat mode). Actions: create (spawn visible workspace child session under current workbench session in sidebar with blank context & optional supervise callback), send (follow-up message keeping child history), read (status + messages), list (session tree), wait (up to 8 children), stop (abort running turn).",
		func(ctx context.Context, in chatSessionIn) (*mcp.CallToolResult, any, error) {
			if s.chatSessionCtrl == nil {
				return fail("independent child sessions are not available in this runtime")
			}
			switch strings.ToLower(strings.TrimSpace(in.Action)) {
			case "create", "spawn":
				if strings.TrimSpace(in.Prompt) == "" {
					return fail("prompt is required for action=create")
				}
				info, err := s.chatSessionCtrl.CreateDelegatedChatSession(ctx, CreateChatSessionRequest{
					CallerSessionID: strings.TrimSpace(in.CallerSessionID),
					Title:           strings.TrimSpace(in.Title),
					Prompt:          strings.TrimSpace(in.Prompt),
					Kind:            strings.TrimSpace(in.Kind),
					WorkDir:         strings.TrimSpace(in.WorkDir),
					Project:         strings.TrimSpace(in.Project),
					Model:           strings.TrimSpace(in.Model),
					Thinking:        strings.TrimSpace(in.Thinking),
					CallbackMode:    strings.TrimSpace(in.CallbackMode),
				})
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(info)
				return textResult(string(b), info)

			case "send", "message":
				if strings.TrimSpace(in.SessionID) == "" || strings.TrimSpace(in.Prompt) == "" {
					return fail("session_id and prompt are required for action=send")
				}
				res, err := s.chatSessionCtrl.SendMessageToChatSession(ctx, SendChatSessionMessageRequest{
					CallerSessionID: strings.TrimSpace(in.CallerSessionID),
					SessionID:       strings.TrimSpace(in.SessionID),
					Prompt:          strings.TrimSpace(in.Prompt),
					CallbackMode:    strings.TrimSpace(in.CallbackMode),
				})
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
				if limit > 100 {
					limit = 100
				}
				res, err := s.chatSessionCtrl.ReadChatSession(ctx, strings.TrimSpace(in.SessionID), limit)
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(res)
				return textResult(string(b), res)

			case "list", "ls":
				limit := in.Limit
				if limit <= 0 {
					limit = 20
				}
				items, err := s.chatSessionCtrl.ListChatSessions(ctx, strings.TrimSpace(in.ParentID), limit)
				if err != nil {
					return fail("%v", err)
				}
				payload := map[string]any{"sessions": items, "count": len(items)}
				b, _ := json.Marshal(payload)
				return textResult(string(b), payload)

			case "wait":
				if len(in.SessionIDs) == 0 {
					return fail("session_ids is required for action=wait")
				}
				if len(in.SessionIDs) > 8 {
					return fail("wait supports at most 8 session_ids at once")
				}
				timeoutSec := in.TimeoutSec
				if timeoutSec <= 0 {
					timeoutSec = 60
				}
				if timeoutSec > 300 {
					timeoutSec = 300
				}
				mode := strings.ToLower(strings.TrimSpace(in.Mode))
				if mode != "any" {
					mode = "all"
				}
				res, err := s.chatSessionCtrl.WaitChatSessions(ctx, in.SessionIDs, time.Duration(timeoutSec)*time.Second, mode)
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(res)
				return textResult(string(b), res)

			case "stop", "abort":
				if strings.TrimSpace(in.SessionID) == "" {
					return fail("session_id is required for action=stop")
				}
				info, err := s.chatSessionCtrl.StopChatSession(ctx, strings.TrimSpace(in.SessionID))
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(info)
				return textResult(string(b), info)

			default:
				return fail("unknown action %q (use create|send|read|list|wait|stop)", in.Action)
			}
		})

	_ = fmt.Sprintf
}
