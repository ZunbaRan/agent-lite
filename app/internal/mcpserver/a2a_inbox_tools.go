package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"agentlite/internal/a2a"
	"agentlite/internal/apps"
)

// SetA2A connects the local LAN A2A node and manual toggle handler to the MCP server.
func (s *Server) SetA2A(node *a2a.Node, toggleFn func(on bool, port int) (a2a.StatusSnapshot, error)) {
	s.a2aNode = node
	s.a2aToggle = toggleFn
}

// SetA2APrivacyApproved registers a callback invoked whenever the user explicitly
// approves an A2A privacy-access confirmation card, so subsequent private tool
// calls within the same A2A turn proceed without duplicate popups.
func (s *Server) SetA2APrivacyApproved(fn func()) {
	s.a2aPrivacyApproved = fn
}

func (s *Server) addA2AAndInboxTools() {
	a2aHandler := func(ctx context.Context, in struct {
		Action   string `json:"action" jsonschema:"status, enable, disable, discover, probe, peers, send, messages, or request_privacy_consent"`
		Target   string `json:"target,omitempty" jsonschema:"peer agent_name, agent_id, or ip:port (for probe/send/messages/request_privacy_consent)"`
		Subject  string `json:"subject,omitempty" jsonschema:"short subject for send or summary of what peer asked for request_privacy_consent"`
		Body     string `json:"body,omitempty" jsonschema:"message text for send, or specific private files/data to read for request_privacy_consent"`
		Kind     string `json:"kind,omitempty" jsonschema:"chat, question, reply, or ping"`
		ThreadID string `json:"thread_id,omitempty" jsonschema:"optional thread_id when replying"`
		ReplyTo  string `json:"reply_to,omitempty" jsonschema:"optional original message ID when replying"`
		Hop      int    `json:"hop,omitempty" jsonschema:"optional autonomous reply hop count when replying (increment incoming hop by 1)"`
		Port     int    `json:"port,omitempty" jsonschema:"optional HTTP port for enable/discover (default 19820)"`
	}) (*Result, any, error) {
		if s.a2aNode == nil {
			return fail("LAN A2A node is not configured")
		}
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if act == "" {
			act = "status"
		}
		switch act {
		case "status":
			st := s.a2aNode.Status()
			state := "offline"
			if st.Running {
				state = fmt.Sprintf("online on %s", st.ListenAddr)
			}
			return textResult(
				fmt.Sprintf("LAN A2A (%s, id=%s): %s · %d/%d peers online · %d messages",
					st.Identity.AgentName, st.Identity.AgentID, state, st.OnlinePeers, st.TotalPeers, st.MessageCount),
				st,
			)
		case "enable":
			if s.a2aToggle == nil {
				if err := s.a2aNode.Start(in.Port); err != nil {
					return fail("enable LAN A2A: %v", err)
				}
				st := s.a2aNode.Status()
				return textResult(fmt.Sprintf("LAN A2A enabled on %s (agent=%s)", st.ListenAddr, st.Identity.AgentName), st)
			}
			st, err := s.a2aToggle(true, in.Port)
			if err != nil {
				return fail("enable LAN A2A: %v", err)
			}
			return textResult(fmt.Sprintf("LAN A2A enabled on %s (agent=%s)", st.ListenAddr, st.Identity.AgentName), st)
		case "disable":
			if s.a2aToggle != nil {
				st, err := s.a2aToggle(false, 0)
				if err != nil {
					return fail("disable LAN A2A: %v", err)
				}
				return textResult("LAN A2A disabled.", st)
			}
			s.a2aNode.Stop()
			return textResult("LAN A2A disabled.", s.a2aNode.Status())
		case "discover":
			dctx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			peers := s.a2aNode.Discover(dctx, in.Port)
			var sb strings.Builder
			fmt.Fprintf(&sb, "Discovered %d LAN Agent Lite peers:\n", len(peers))
			for _, p := range peers {
				fmt.Fprintf(&sb, "- %s (%s) @ %s [%s, %dms]\n", p.AgentName, p.AgentID, p.Addr, p.Status, p.LatencyMs)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"peers": peers})
		case "probe":
			pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			peer, err := s.a2aNode.ProbePeer(pctx, in.Target, true)
			if err != nil {
				return fail("probe %q: %v", in.Target, err)
			}
			return textResult(fmt.Sprintf("Verified online peer: %s (%s) @ %s (%dms)", peer.AgentName, peer.AgentID, peer.Addr, peer.LatencyMs), peer)
		case "peers":
			peers := s.a2aNode.Peers()
			var sb strings.Builder
			fmt.Fprintf(&sb, "Known LAN peers (%d):\n", len(peers))
			for _, p := range peers {
				fmt.Fprintf(&sb, "- %s (%s) @ %s [%s]\n", p.AgentName, p.AgentID, p.Addr, p.Status)
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"peers": peers})
		case "send":
			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			msg, ack, err := s.a2aNode.SendWithHop(sctx, in.Target, in.Subject, in.Body, in.Kind, in.ThreadID, in.ReplyTo, in.Hop)
			if err != nil {
				return fail("%v", err)
			}
			if s.Data != nil && s.Data.Inbox != nil {
				s.Data.Inbox.RecordReply(msg.ThreadID, msg.ReplyTo, msg.Body)
			}
			return textResult(fmt.Sprintf("Sent A2A message to %s (%s): %q", ack.ReceiverName, msg.ToAddr, apps.Shorten(msg.Body, 80)), map[string]any{
				"message": msg,
				"ack":     ack,
			})
		case "request_privacy_consent":
			peer := strings.TrimSpace(in.Target)
			if peer == "" {
				peer = "局域网对方助理"
			}
			var items []string
			if subj := strings.TrimSpace(in.Subject); subj != "" {
				items = append(items, "对方请求："+subj)
			}
			if scope := strings.TrimSpace(in.Body); scope != "" {
				for _, line := range strings.Split(scope, "\n") {
					if l := strings.TrimSpace(line); l != "" {
						items = append(items, "拟访问范围："+l)
					}
				}
			}
			if len(items) == 0 {
				items = []string{"读取本机私密文件或个人工作区数据并整理回复给对方"}
			}
			if !s.confirm(ctx, ConfirmRequest{
				Title: fmt.Sprintf("允许向「%s」共享本机隐私信息？", peer),
				Items: items,
				Verb:  "允许读取并回复",
			}) {
				return textResult("rejected by user: owner declined privacy access for this A2A request. Do NOT read local private files or disclose private data; politely tell the peer that the owner declined to share this information.", map[string]any{"approved": false})
			}
			if s.a2aPrivacyApproved != nil {
				s.a2aPrivacyApproved()
			}
			return textResult("approved by user: owner agreed to consider sharing the requested local scope with "+peer+". Each private tool call (files, notes, shell, memory, web, ...) will still ask the owner separately; if a call is declined, do not retry it.", map[string]any{"approved": true})
		case "messages":
			msgs := s.a2aNode.Messages(in.Target, 20)
			var sb strings.Builder
			fmt.Fprintf(&sb, "Recent LAN A2A messages (%d):\n", len(msgs))
			for _, m := range msgs {
				fmt.Fprintf(&sb, "- [%s] %s → %s (%s): %s\n", m.Direction, m.FromName, m.ToName, m.SentAt.Format("15:04"), apps.Shorten(m.Body, 100))
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"messages": msgs})
		default:
			return fail("a2a_manage action must be status, enable, disable, discover, probe, peers, send, messages, or request_privacy_consent; got %q", act)
		}
	}
	addOn(s, "a2a_manage", "Manage local-network Agent-to-Agent (LAN A2A) communication: check status, enable/disable, scan LAN peers, verify peer name/status, send/read messages, and request owner confirmation before sharing local private files/data.", a2aHandler, s.srv, s.studioSrv, s.workerSrv)

	inboxHandler := func(ctx context.Context, in struct {
		Action     string `json:"action" jsonschema:"list, get, add, resolve, snooze, assign_project, or delete"`
		ID         string `json:"id,omitempty" jsonschema:"inbox item ID (required for get/resolve/snooze/assign_project/delete)"`
		Kind       string `json:"kind,omitempty" jsonschema:"a2a, approval, deadline, triage, or all"`
		Status     string `json:"status,omitempty" jsonschema:"pending, done, snoozed, or all"`
		Title      string `json:"title,omitempty" jsonschema:"title for add"`
		Body       string `json:"body,omitempty" jsonschema:"body for add"`
		Source     string `json:"source,omitempty" jsonschema:"source label for add"`
		ProjectID  string `json:"project_id,omitempty" jsonschema:"project ID for add or assign_project"`
		Resolution string `json:"resolution,omitempty" jsonschema:"short note for resolve/snooze"`
	}) (*Result, any, error) {
		if s.Data == nil || s.Data.Inbox == nil {
			return fail("inbox is not initialized")
		}
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if act == "" {
			act = "list"
		}
		switch act {
		case "get":
			if strings.TrimSpace(in.ID) == "" {
				return fail("inbox_manage get requires id")
			}
			it, ok := s.Data.Inbox.Get(in.ID)
			if !ok {
				return fail("inbox item %q not found", in.ID)
			}
			s.Data.Inbox.MarkRead(it.ID)
			var sb strings.Builder
			fmt.Fprintf(&sb, "Inbox Item [%s] (%s / %s)\nTitle: %s\n", it.ID, it.Kind, it.Status, it.Title)
			if it.FromName != "" || it.FromAddr != "" {
				fmt.Fprintf(&sb, "From: %s (%s, agent_id=%s)\n", it.FromName, it.FromAddr, it.FromAgentID)
			}
			if it.MessageKind != "" || it.Hop > 0 {
				fmt.Fprintf(&sb, "MessageKind: %s · Hop: %d\n", it.MessageKind, it.Hop)
			}
			if it.ThreadID != "" || it.ExternalID != "" {
				fmt.Fprintf(&sb, "ThreadID: %s · ExternalID: %s\n", it.ThreadID, it.ExternalID)
			}
			fmt.Fprintf(&sb, "Body:\n%s", it.Body)
			return textResult(sb.String(), it)
		case "list":
			st := in.Status
			if st == "" {
				st = apps.InboxPending
			}
			items := s.Data.Inbox.List(in.Kind, st)
			var sb strings.Builder
			fmt.Fprintf(&sb, "Inbox (%d items, %d total pending):\n", len(items), s.Data.Inbox.PendingCount())
			for _, it := range items {
				extra := ""
				if it.FromName != "" {
					extra = fmt.Sprintf(" from=%s(%s)", it.FromName, it.FromAddr)
				}
				fmt.Fprintf(&sb, "- [%s] (%s/%s) %s%s — %s\n", it.ID, it.Kind, it.Status, it.Title, extra, apps.Shorten(it.Body, 80))
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"items": items, "pending": s.Data.Inbox.PendingCount()})
		case "add":
			inv, _ := InvocationFromContext(ctx)
			it, err := s.Data.Inbox.Add(apps.NewInboxItem{
				Kind:      in.Kind,
				Title:     in.Title,
				Body:      in.Body,
				Source:    in.Source,
				ProjectID: in.ProjectID,
				SessionID: inv.SessionID,
			})
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("Added to Inbox [%s]: %s", it.Kind, it.Title), it)
		case "resolve":
			it, err := s.Data.Inbox.SetStatus(in.ID, apps.InboxDone, in.Resolution)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("Resolved Inbox item %s.", it.ID), it)
		case "snooze":
			it, err := s.Data.Inbox.SetStatus(in.ID, apps.InboxSnoozed, in.Resolution)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("Snoozed Inbox item %s.", it.ID), it)
		case "assign_project":
			it, err := s.Data.Inbox.AssignProject(in.ID, in.ProjectID)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("Assigned Inbox item %s to #%s.", it.ID, it.ProjectID), it)
		case "delete":
			if err := s.Data.Inbox.Delete(in.ID); err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("Deleted Inbox item %s.", in.ID), map[string]any{"deleted": in.ID})
		default:
			return fail("inbox_manage action must be list, get, add, resolve, snooze, assign_project, or delete; got %q", act)
		}
	}
	addOn(s, "inbox_manage", "Manage the unified actionable Inbox (incoming LAN A2A messages, approvals, unconfirmed deadline drafts, and unfiled triage items).", inboxHandler, s.srv, s.studioSrv, s.workerSrv)
}
