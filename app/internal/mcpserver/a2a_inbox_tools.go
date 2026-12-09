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

func (s *Server) addA2AAndInboxTools() {
	a2aHandler := func(ctx context.Context, in struct {
		Action   string `json:"action" jsonschema:"status, enable, disable, discover, probe, peers, send, or messages"`
		Target   string `json:"target,omitempty" jsonschema:"peer agent_name, agent_id, or ip:port (for probe/send/messages)"`
		Subject  string `json:"subject,omitempty" jsonschema:"short subject for send"`
		Body     string `json:"body,omitempty" jsonschema:"message text for send"`
		Kind     string `json:"kind,omitempty" jsonschema:"chat, question, reply, or ping"`
		ThreadID string `json:"thread_id,omitempty" jsonschema:"optional thread_id when replying"`
		ReplyTo  string `json:"reply_to,omitempty" jsonschema:"optional original message ID when replying"`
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
			msg, ack, err := s.a2aNode.Send(sctx, in.Target, in.Subject, in.Body, in.Kind, in.ThreadID, in.ReplyTo)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("Sent A2A message to %s (%s): %q", ack.ReceiverName, msg.ToAddr, apps.Shorten(msg.Body, 80)), map[string]any{
				"message": msg,
				"ack":     ack,
			})
		case "messages":
			msgs := s.a2aNode.Messages(in.Target, 20)
			var sb strings.Builder
			fmt.Fprintf(&sb, "Recent LAN A2A messages (%d):\n", len(msgs))
			for _, m := range msgs {
				fmt.Fprintf(&sb, "- [%s] %s → %s (%s): %s\n", m.Direction, m.FromName, m.ToName, m.SentAt.Format("15:04"), apps.Shorten(m.Body, 100))
			}
			return textResult(strings.TrimSpace(sb.String()), map[string]any{"messages": msgs})
		default:
			return fail("a2a_manage action must be status, enable, disable, discover, probe, peers, send, or messages; got %q", act)
		}
	}
	addOn(s, "a2a_manage", "Manage local-network Agent-to-Agent (LAN A2A) communication: check status, manually enable/disable, scan LAN peers, verify peer name/status, and send/read messages across Agent Lite machines.", a2aHandler, s.srv, s.studioSrv, s.workerSrv)

	inboxHandler := func(ctx context.Context, in struct {
		Action     string `json:"action" jsonschema:"list, add, resolve, snooze, assign_project, or delete"`
		ID         string `json:"id,omitempty" jsonschema:"inbox item ID"`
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
			it, err := s.Data.Inbox.Add(apps.NewInboxItem{
				Kind:      in.Kind,
				Title:     in.Title,
				Body:      in.Body,
				Source:    in.Source,
				ProjectID: in.ProjectID,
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
			return fail("inbox_manage action must be list, add, resolve, snooze, assign_project, or delete; got %q", act)
		}
	}
	addOn(s, "inbox_manage", "Manage the unified actionable Inbox (incoming LAN A2A messages, approvals, unconfirmed deadline drafts, and unfiled triage items).", inboxHandler, s.srv, s.studioSrv, s.workerSrv)
}
