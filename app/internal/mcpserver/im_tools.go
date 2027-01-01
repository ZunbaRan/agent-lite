package mcpserver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/im"
)

// IMController bridges unified AI-Native IM (Contacts, DMs, Mixed Groups,
// LanOffice/Studio/Project Collaboration Cards, local Whisper Secretary, and
// Agent-to-Agent Diplomatic Liaison exchanges) into the local MCP server.
type IMController interface {
	IMListContacts(ctx context.Context) ([]im.Contact, error)
	IMListConversations(ctx context.Context, filter string) ([]im.Conversation, error)
	IMOpenDM(ctx context.Context, target, peerBotID string) (im.Conversation, error)
	IMCreateGroup(ctx context.Context, title string, members []string) (im.Conversation, error)
	IMReadMessages(ctx context.Context, convID, lane, exchangeID string, limit int) ([]im.Message, error)
	IMSendMessage(ctx context.Context, sessionID, convID string, req im.SendMessageRequest) (im.Message, error)
	IMShareCollab(ctx context.Context, sessionID, convID string, card im.CollabCard, body string) (im.Message, error)
	IMSecretaryStatus(ctx context.Context) (im.SecretarySnapshot, error)
	IMLiaisonAsk(ctx context.Context, sessionID string, req im.LiaisonAskRequest) (im.Message, error)
	IMLiaisonConsultOwner(ctx context.Context, sessionID, exchangeID, question string, options []string) (string, error)
	IMLiaisonReply(ctx context.Context, sessionID, convID, exchangeID, answer, state string) (im.Message, error)
}

// SetIMController attaches the runtime IM controller to the MCP server.
func (s *Server) SetIMController(ctrl IMController) {
	s.imCtrl = ctrl
}

type imManageArgs struct {
	Action       string   `json:"action" jsonschema:"Action: contacts | chats | open_dm | create_group | read | send | share_collab | secretary_digest"`
	Filter       string   `json:"filter,omitempty" jsonschema:"Optional filter for chats: all | people | bots | groups"`
	Target       string   `json:"target,omitempty" jsonschema:"Contact @handle, PersonID, UID, or display name (for open_dm or send)"`
	PeerBotID    string   `json:"peer_bot_id,omitempty" jsonschema:"Optional exposed Bot ID on target contact when opening a 1:1 Bot DM"`
	ConvID       string   `json:"conv_id,omitempty" jsonschema:"Conversation ID (dm-... or imgrp-...)"`
	Title        string   `json:"title,omitempty" jsonschema:"Group title (for create_group) or collaboration card title (for share_collab)"`
	Members      []string `json:"members,omitempty" jsonschema:"Member @handles / PersonIDs / UIDs for create_group"`
	Body         string   `json:"body,omitempty" jsonschema:"Message text body (sent visibly as your Bot/Assistant identity, never impersonating a human click)"`
	ReplyTo      string   `json:"reply_to,omitempty" jsonschema:"Optional parent msg_id when replying"`
	Lane         string   `json:"lane,omitempty" jsonschema:"Optional lane filter for read: all | chat | exchange"`
	ExchangeID   string   `json:"exchange_id,omitempty" jsonschema:"Optional exchange_id filter for read"`
	Limit        int      `json:"limit,omitempty" jsonschema:"Optional message count limit for read (default 50)"`
	ArtifactKind string   `json:"artifact_kind,omitempty" jsonschema:"For share_collab: doc | sheet | slides | canvas | whiteboard | project | readex | app"`
	ProjectID    string   `json:"project_id,omitempty" jsonschema:"For share_collab: shared project ID (t-...)"`
	ArtifactID   string   `json:"artifact_id,omitempty" jsonschema:"For share_collab: artifact/deliverable ID"`
	StudioRoot   string   `json:"studio_root,omitempty" jsonschema:"For share_collab: Artifacts Studio workspace root ID"`
	Summary      string   `json:"summary,omitempty" jsonschema:"Optional 1-line summary for share_collab"`
}

type imLiaisonArgs struct {
	Action       string   `json:"action" jsonschema:"Action: ask | consult_owner | reply"`
	Target       string   `json:"target,omitempty" jsonschema:"For ask: coworker @handle, PersonID, UID, or display name whose Liaison Assistant to negotiate with"`
	Goal         string   `json:"goal,omitempty" jsonschema:"For ask: brief polite objective of the negotiation (strip blunt/private remarks from user's raw prompt)"`
	Questions    []string `json:"questions,omitempty" jsonschema:"For ask: 1-4 clear, self-contained questions for the coworker's Liaison Assistant"`
	Context      string   `json:"context,omitempty" jsonschema:"For ask: strictly non-private background facts you were asked to share"`
	ConvID       string   `json:"conv_id,omitempty" jsonschema:"For reply: parent DM conversation ID"`
	ExchangeID   string   `json:"exchange_id,omitempty" jsonschema:"For consult_owner or reply: active exchange_id"`
	Question     string   `json:"question,omitempty" jsonschema:"For consult_owner: short low-friction question to ask your own human owner privately"`
	QuickOptions []string `json:"quick_options,omitempty" jsonschema:"For consult_owner: 2-4 one-tap quick answer chips for your human owner"`
	Body         string   `json:"body,omitempty" jsonschema:"For reply: polite structured response sent back to the peer's Liaison Assistant"`
	State        string   `json:"state,omitempty" jsonschema:"For reply: answered | settled | waiting_human"`
}

func (s *Server) addIMTools() {
	imHandler := func(ctx context.Context, a imManageArgs) (*mcp.CallToolResult, any, error) {
		ctrl := s.imCtrl
		if ctrl == nil {
			return fail("unified IM runtime is not mounted in this environment")
		}
		inv := s.invocation(ctx)
		act := strings.ToLower(strings.TrimSpace(a.Action))
		jsonOK := func(v any) (*mcp.CallToolResult, any, error) {
			raw, _ := json.MarshalIndent(v, "", "  ")
			return textResult(string(raw), nil)
		}
		switch act {
		case "contacts", "list_contacts", "directory":
			list, err := ctrl.IMListContacts(ctx)
			if err != nil {
				return fail("im contacts: %v", err)
			}
			return jsonOK(map[string]any{"contacts": list})

		case "chats", "conversations", "list":
			list, err := ctrl.IMListConversations(ctx, a.Filter)
			if err != nil {
				return fail("im chats: %v", err)
			}
			return jsonOK(map[string]any{"conversations": list})

		case "open_dm", "dm":
			if strings.TrimSpace(a.Target) == "" {
				return fail("target (@handle, PersonID, or name) is required for open_dm")
			}
			conv, err := ctrl.IMOpenDM(ctx, a.Target, a.PeerBotID)
			if err != nil {
				return fail("im open_dm: %v", err)
			}
			return jsonOK(conv)

		case "create_group", "group":
			if strings.TrimSpace(a.Title) == "" {
				return fail("title is required for create_group")
			}
			conv, err := ctrl.IMCreateGroup(ctx, a.Title, a.Members)
			if err != nil {
				return fail("im create_group: %v", err)
			}
			return jsonOK(conv)

		case "read", "messages":
			convID := strings.TrimSpace(a.ConvID)
			if convID == "" && strings.TrimSpace(a.Target) != "" {
				conv, err := ctrl.IMOpenDM(ctx, a.Target, a.PeerBotID)
				if err != nil {
					return fail("resolve target %q: %v", a.Target, err)
				}
				convID = conv.ID
			}
			if convID == "" {
				return fail("conv_id (or target) is required for read")
			}
			limit := a.Limit
			if limit <= 0 {
				limit = 50
			}
			msgs, err := ctrl.IMReadMessages(ctx, convID, a.Lane, a.ExchangeID, limit)
			if err != nil {
				return fail("im read: %v", err)
			}
			return jsonOK(map[string]any{"conv_id": convID, "messages": msgs})

		case "send":
			convID := strings.TrimSpace(a.ConvID)
			if convID == "" && strings.TrimSpace(a.Target) != "" {
				conv, err := ctrl.IMOpenDM(ctx, a.Target, a.PeerBotID)
				if err != nil {
					return fail("resolve target %q: %v", a.Target, err)
				}
				convID = conv.ID
			}
			if convID == "" || strings.TrimSpace(a.Body) == "" {
				return fail("conv_id (or target) and body are required for send")
			}
			msg, err := ctrl.IMSendMessage(ctx, inv.SessionID, convID, im.SendMessageRequest{
				Body:    a.Body,
				ReplyTo: a.ReplyTo,
			})
			if err != nil {
				return fail("im send: %v", err)
			}
			return jsonOK(msg)

		case "share_collab":
			convID := strings.TrimSpace(a.ConvID)
			if convID == "" && strings.TrimSpace(a.Target) != "" {
				conv, err := ctrl.IMOpenDM(ctx, a.Target, a.PeerBotID)
				if err != nil {
					return fail("resolve target %q: %v", a.Target, err)
				}
				convID = conv.ID
			}
			if convID == "" || strings.TrimSpace(a.Title) == "" {
				return fail("conv_id (or target) and title are required for share_collab")
			}
			kind := strings.TrimSpace(a.ArtifactKind)
			if kind == "" {
				kind = "doc"
			}
			msg, err := ctrl.IMShareCollab(ctx, inv.SessionID, convID, im.CollabCard{
				ArtifactKind: kind,
				ProjectID:    strings.TrimSpace(a.ProjectID),
				ArtifactID:   strings.TrimSpace(a.ArtifactID),
				StudioRoot:   strings.TrimSpace(a.StudioRoot),
				Title:        strings.TrimSpace(a.Title),
				Summary:      strings.TrimSpace(a.Summary),
			}, a.Body)
			if err != nil {
				return fail("im share_collab: %v", err)
			}
			return jsonOK(msg)

		case "secretary_digest", "digest":
			snap, err := ctrl.IMSecretaryStatus(ctx)
			if err != nil {
				return fail("im secretary_digest: %v", err)
			}
			return jsonOK(snap)

		default:
			return fail("im_manage action must be contacts, chats, open_dm, create_group, read, send, share_collab, or secretary_digest; got %q", a.Action)
		}
	}

	liaisonHandler := func(ctx context.Context, a imLiaisonArgs) (*mcp.CallToolResult, any, error) {
		ctrl := s.imCtrl
		if ctrl == nil {
			return fail("unified IM runtime is not mounted in this environment")
		}
		inv := s.invocation(ctx)
		act := strings.ToLower(strings.TrimSpace(a.Action))
		jsonOK := func(v any) (*mcp.CallToolResult, any, error) {
			raw, _ := json.MarshalIndent(v, "", "  ")
			return textResult(string(raw), nil)
		}
		switch act {
		case "ask":
			if strings.TrimSpace(a.Target) == "" || (strings.TrimSpace(a.Goal) == "" && len(a.Questions) == 0) {
				return fail("target and goal/questions are required for im_liaison(ask)")
			}
			msg, err := ctrl.IMLiaisonAsk(ctx, inv.SessionID, im.LiaisonAskRequest{
				Target:    a.Target,
				Goal:      a.Goal,
				Questions: a.Questions,
				Context:   a.Context,
			})
			if err != nil {
				return fail("im_liaison ask: %v", err)
			}
			return jsonOK(msg)

		case "consult_owner":
			if strings.TrimSpace(a.ExchangeID) == "" || strings.TrimSpace(a.Question) == "" {
				return fail("exchange_id and question are required for im_liaison(consult_owner)")
			}
			res, err := ctrl.IMLiaisonConsultOwner(ctx, inv.SessionID, a.ExchangeID, a.Question, a.QuickOptions)
			if err != nil {
				return fail("im_liaison consult_owner: %v", err)
			}
			return textResult(res, nil)

		case "reply":
			if strings.TrimSpace(a.ConvID) == "" || strings.TrimSpace(a.ExchangeID) == "" || strings.TrimSpace(a.Body) == "" {
				return fail("conv_id, exchange_id, and body are required for im_liaison(reply)")
			}
			msg, err := ctrl.IMLiaisonReply(ctx, inv.SessionID, a.ConvID, a.ExchangeID, a.Body, a.State)
			if err != nil {
				return fail("im_liaison reply: %v", err)
			}
			return jsonOK(msg)

		default:
			return fail("im_liaison action must be ask, consult_owner, or reply; got %q", a.Action)
		}
	}

	addOn(s, "im_manage", "Unified Team & LAN Instant Messaging: list contacts and exposed Bots, open DMs or mixed groups, read/send messages (visibly badged as Bot/Assistant), share live LanOffice/Studio/Project collaboration cards, and inspect unread AI Secretary digests.", imHandler, s.srv, s.studioSrv)
	addOn(s, "im_liaison", "Agent-to-Agent Diplomatic Liaison: let the user's Agent contact a coworker's Liaison Assistant to negotiate schedules or exchange non-private info without forcing the humans to phrase formal messages directly; consult the local owner privately when human input/consent is needed.", liaisonHandler, s.srv, s.studioSrv)
}
