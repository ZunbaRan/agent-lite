package shell

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"agentlite/internal/apps"
	"agentlite/internal/im"
	"agentlite/internal/mcpserver"
)

// IMForeignTurnScope tracks a cross-owner autonomous wakeup turn on any session
// (an exposed specialist Bot woken via 1:1 DM or @mention in a mixed group, an
// isolated im-liaison-<exchangeID> Diplomatic Liaison turn, a reply-summary
// callback on main, or a delegated task-* child session spawned from one).
//
// While active on a session, CheckA2AToolPrivacyForSession enforces default-deny
// privacy gating on every local file, bash, personal memory, private ownChat,
// calendar, note, todo, web_search, and external MCP tool call unless the local
// human owner explicitly approves that specific call.
type IMForeignTurnScope struct {
	SessionID     string
	ParentSessID  string
	FromName      string
	FromHandle    string
	FromUID       string
	FromPersonID  string
	ConvID        string
	ConvTitle     string
	BackingProjID string
	ExchangeID    string
	Hop           int
	ReplyOnly     bool
	ScopeApproved bool
}

var (
	imForeignMu  sync.Mutex
	imForeignMap = map[*Shell]map[string]IMForeignTurnScope{}
)

func imForeignRegistry(s *Shell) map[string]IMForeignTurnScope {
	m := imForeignMap[s]
	if m == nil {
		m = map[string]IMForeignTurnScope{}
		imForeignMap[s] = m
	}
	return m
}

// BeginIMForeignTurn registers a cross-owner privacy gate on sessionID and
// returns an idempotent cleanup closure that removes it when the turn ends.
func (s *Shell) BeginIMForeignTurn(scope IMForeignTurnScope) func() {
	if s == nil {
		return func() {}
	}
	sid := strings.TrimSpace(scope.SessionID)
	if sid == "" {
		sid = mainSessionID
	}
	scope.SessionID = sid
	imForeignMu.Lock()
	imForeignRegistry(s)[sid] = scope
	imForeignMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			imForeignMu.Lock()
			if m := imForeignMap[s]; m != nil {
				delete(m, sid)
			}
			imForeignMu.Unlock()
		})
	}
}

// InheritIMForeignTurn propagates any active cross-owner privacy gate from
// parentSessionID onto childSessionID (e.g. when an exposed Bot calls
// delegate_work or spawns a child task-* session).
func (s *Shell) InheritIMForeignTurn(parentSessionID, childSessionID string) func() {
	if s == nil {
		return func() {}
	}
	parent := strings.TrimSpace(parentSessionID)
	child := strings.TrimSpace(childSessionID)
	if parent == "" || child == "" || parent == child {
		return func() {}
	}
	scope, ok := s.IMForeignTurnForSession(parent)
	if !ok {
		return func() {}
	}
	scope.ParentSessID = parent
	scope.SessionID = child
	return s.BeginIMForeignTurn(scope)
}

// IMForeignTurnForSession returns the active cross-owner scope for sessionID, if any.
func (s *Shell) IMForeignTurnForSession(sessionID string) (IMForeignTurnScope, bool) {
	if s == nil {
		return IMForeignTurnScope{}, false
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = mainSessionID
	}
	imForeignMu.Lock()
	defer imForeignMu.Unlock()
	m := imForeignMap[s]
	if m == nil {
		return IMForeignTurnScope{}, false
	}
	sc, ok := m[sid]
	return sc, ok
}

// IsSessionCrossOwnerForeign reports whether sessionID is an isolated Liaison
// session, an IM room/Bot wakeup turn, or currently running under a cross-owner
// foreign turn scope. Cross-owner turns never record into or read private 1:1
// ownChat memory.
func (s *Shell) IsSessionCrossOwnerForeign(sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if strings.HasPrefix(sid, "im-liaison-") || strings.HasPrefix(sid, "im-bot-") {
		return true
	}
	_, ok := s.IMForeignTurnForSession(sid)
	return ok
}

// CheckIMForeignToolPrivacyForSession enforces default-deny privacy isolation
// for all sessions woken by another user or external Bot over unified IM.
func (s *Shell) CheckIMForeignToolPrivacyForSession(sessionID, toolName string, input map[string]any) (block bool, reason string) {
	scope, ok := s.IMForeignTurnForSession(sessionID)
	if !ok {
		return false, ""
	}
	base := a2aNormalizedTool(toolName)
	action := strings.ToLower(strings.TrimSpace(a2aInputString(input, "action")))

	sensitive := true
	switch base {
	case "im_manage":
		switch action {
		case "read", "messages":
			if scope.ConvID != "" && strings.TrimSpace(a2aInputString(input, "conv_id")) == scope.ConvID {
				sensitive = false
			}
		case "send":
			if scope.ReplyOnly || scope.Hop >= im.MaxAutoReplyHop {
				return true, "Blocked: reply-summary turn or auto-reply hop limit reached — do not send another outbound IM message."
			}
			if scope.ConvID != "" && strings.TrimSpace(a2aInputString(input, "conv_id")) == scope.ConvID {
				sensitive = false
			}
		}
	case "im_liaison":
		switch action {
		case "consult_owner":
			// Asking our OWN human owner privately via low-friction Secretary Ask Card is always safe.
			if scope.ExchangeID != "" && strings.TrimSpace(a2aInputString(input, "exchange_id")) == scope.ExchangeID {
				sensitive = false
			}
		case "reply":
			if scope.ReplyOnly || scope.Hop >= im.MaxHop {
				return true, "Blocked: liaison hop limit reached — do not send another outbound liaison reply."
			}
			if scope.ConvID != "" && scope.ExchangeID != "" &&
				strings.TrimSpace(a2aInputString(input, "conv_id")) == scope.ConvID &&
				strings.TrimSpace(a2aInputString(input, "exchange_id")) == scope.ExchangeID {
				sensitive = false
			}
		}
	case "project_space":
		// Shared Backing Project read-only lookup is permitted only when the
		// call names that project through the parameter the tool actually
		// reads ("id"). "list" enumerates every local project and always asks.
		if scope.BackingProjID != "" && isSharedProjectSpaceReadAction(action) &&
			strings.TrimSpace(a2aInputString(input, "id")) == scope.BackingProjID {
			sensitive = false
		}
	case "wiki_manage":
		// The wiki tool selects its store by "target" alone; an empty or
		// personal target is the owner's private wiki and always asks.
		if scope.BackingProjID != "" && isSharedProjectWikiReadAction(action) &&
			strings.TrimSpace(a2aInputString(input, "target")) == "project:"+scope.BackingProjID {
			sensitive = false
		}
	case "skill_read", "show_card", "close_fragment":
		// Safe for an A2A inbox turn, but a remote controller's prompt must
		// not read personal SKILL.md files or drive the owner's desktop
		// cards without approval.
		sensitive = true
	case "read_own_chat":
		// Private 1:1 owner chat history is strictly off-limits in cross-owner contexts unless explicitly approved.
		sensitive = true
	default:
		sensitive = isA2APrivacySensitiveTool(toolName, base)
	}

	if !sensitive {
		return false, ""
	}
	if scope.ReplyOnly {
		return true, fmt.Sprintf("Blocked: this turn only delivers the settled Liaison/IM reply from %s to the local owner; do not call %s.", scope.FromName, base)
	}

	peerLabel := strings.TrimSpace(scope.FromName)
	if strings.TrimSpace(scope.FromHandle) != "" {
		peerLabel += " (@" + strings.TrimPrefix(strings.TrimSpace(scope.FromHandle), "@") + ")"
	}
	if peerLabel == "" {
		peerLabel = "外部联系人"
	}
	items := []string{
		"请求来源：" + peerLabel,
	}
	if scope.ConvTitle != "" {
		items = append(items, "所属会话："+apps.Shorten(scope.ConvTitle, 56))
	}
	items = append(items, "拟执行操作："+describeA2APrivacyToolCall(base, input))
	items = append(items, "仅授权本次调用；后续每次访问本机隐私数据都会单独确认")

	// The requester may be a delegated project task running in the
	// background. Its approval belongs to that thread, never the active chat.
	confirmFn := func(ctx context.Context, req mcpserver.ConfirmRequest) bool {
		return s.confirmForSession(ctx, scope.SessionID, req)
	}
	if s.a2aConfirm != nil {
		confirmFn = s.a2aConfirm
	}
	ctx, cancel := context.WithTimeout(context.Background(), mcpserver.ConfirmTimeout)
	defer cancel()
	approved := confirmFn(ctx, mcpserver.ConfirmRequest{
		Title: fmt.Sprintf("允许向「%s」共享本机隐私信息？", scope.FromName),
		Items: items,
		Verb:  "允许本次操作",
	})
	if !approved {
		return true, fmt.Sprintf("Owner declined privacy authorization for %s. Do NOT access local files, shell, or personal memory; reply politely that the owner did not authorize sharing this private local data (or use im_liaison consult_owner to ask the owner directly).", peerLabel)
	}
	return false, ""
}

// isSharedProjectSpaceReadAction lists the project_space actions that only
// read one project named by "id".
func isSharedProjectSpaceReadAction(action string) bool {
	switch action {
	case "read_notes", "read_rules", "read_subpage", "read_deliverable", "list_deliverables":
		return true
	}
	return false
}

// isSharedProjectWikiReadAction lists the wiki_manage actions that only read
// the wiki named by "target".
func isSharedProjectWikiReadAction(action string) bool {
	switch action {
	case "index", "read", "search":
		return true
	}
	return false
}
