package control

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"agentlite/internal/im"
)

// IMKnockClientRequest initiates a passport-signed LAN contact knock via POST /v1/im/knock.
type IMKnockClientRequest struct {
	URL            string `json:"url"`
	TLSFingerprint string `json:"tls_fingerprint,omitempty"`
	Note           string `json:"note,omitempty"`
}

// IMShareCollabRequest posts a live collaboration card into an IM conversation.
type IMShareCollabRequest struct {
	Card im.CollabCard `json:"card"`
	Body string        `json:"body,omitempty"`
}

// IMDraftActionRequest sends or dismisses a local Whisper Secretary draft.
type IMDraftActionRequest struct {
	ConvID string `json:"conv_id"`
	Body   string `json:"body,omitempty"` // optional edited override before human Send
}

// IMLiaisonConsultAnswerRequest answers a pending LiaisonConsultPrompt from the owner.
type IMLiaisonConsultAnswerRequest struct {
	Answer string `json:"answer"`
}

// IMBackend is implemented by Live GUI ControlBridge (and optionally Headless)
// to expose unified AI-Native IM over /v1/im/*.
type IMBackend interface {
	IMContacts(ctx context.Context) ([]im.Contact, error)
	IMDiscover(ctx context.Context) ([]im.Contact, error)
	IMKnock(ctx context.Context, req IMKnockClientRequest) (im.ContactKnockRecord, error)
	IMListKnocks(ctx context.Context) ([]im.ContactKnockRecord, error)
	IMDecideKnock(ctx context.Context, knockID string, approve bool) (im.ContactKnockRecord, error)
	IMConversations(ctx context.Context, filter string) ([]im.Conversation, error)
	IMCreateConversation(ctx context.Context, req im.CreateConversationRequest) (im.Conversation, error)
	IMUpdateMembers(ctx context.Context, convID string, req im.UpdateMembersRequest) (im.Conversation, error)
	IMMessages(ctx context.Context, convID, lane, exchangeID string, limit int) ([]im.Message, error)
	IMSend(ctx context.Context, convID string, req im.SendMessageRequest) (im.Message, error)
	IMMarkRead(ctx context.Context, convID string, readSeq int64) (map[string]any, error)
	IMShareCollab(ctx context.Context, convID string, req IMShareCollabRequest) (im.Message, error)
	IMSecretary(ctx context.Context) (im.SecretarySnapshot, error)
	IMRunTriage(ctx context.Context, convID string) (im.SecretarySnapshot, error)
	IMSendDraft(ctx context.Context, req IMDraftActionRequest) (im.Message, error)
	IMDismissDraft(ctx context.Context, convID string) (map[string]any, error)
	IMSetBusy(ctx context.Context, cfg im.BusyAutoReplyConfig) (im.BusyAutoReplyConfig, error)
	IMLiaisonAsk(ctx context.Context, req im.LiaisonAskRequest) (im.Message, error)
	IMLiaisonConsults(ctx context.Context) ([]im.LiaisonConsultPrompt, error)
	IMAnswerLiaisonConsult(ctx context.Context, exchangeID string, answer string) (map[string]any, error)
}

func dispatchIM(ctx context.Context, r *http.Request, path string, b Backend) (any, bool, error) {
	if path != "/v1/im" && !strings.HasPrefix(path, "/v1/im/") {
		return nil, false, nil
	}
	ib, ok := b.(IMBackend)
	if !ok {
		return nil, true, ErrUnsupportedHeadless("IM runtime is not available on this backend")
	}
	m := r.Method
	q := r.URL.Query()
	parts := splitPath(strings.TrimPrefix(path, "/v1/im"))
	if len(parts) == 0 {
		if m != http.MethodGet {
			return nil, true, methodNotAllowed(m)
		}
		convs, err := ib.IMConversations(ctx, q.Get("filter"))
		if err != nil {
			return nil, true, err
		}
		sec, _ := ib.IMSecretary(ctx)
		return map[string]any{"conversations": convs, "secretary": sec}, true, nil
	}

	switch parts[0] {
	case "contacts":
		if len(parts) == 1 && m == http.MethodGet {
			list, err := ib.IMContacts(ctx)
			return map[string]any{"contacts": list}, true, err
		}
	case "discover":
		if len(parts) == 1 && m == http.MethodPost {
			list, err := ib.IMDiscover(ctx)
			return map[string]any{"contacts": list}, true, err
		}
	case "knock":
		if len(parts) == 1 && m == http.MethodPost {
			var req IMKnockClientRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, true, err
			}
			res, err := ib.IMKnock(ctx, req)
			return res, true, err
		}
	case "knocks":
		if len(parts) == 1 && m == http.MethodGet {
			list, err := ib.IMListKnocks(ctx)
			return map[string]any{"knocks": list}, true, err
		}
		if len(parts) == 3 && parts[2] == "decide" && m == http.MethodPost {
			var req im.ContactKnockDecision
			if err := decodeJSON(r, &req); err != nil {
				return nil, true, err
			}
			res, err := ib.IMDecideKnock(ctx, parts[1], req.Approve)
			return res, true, err
		}
	case "conversations":
		switch {
		case len(parts) == 1 && m == http.MethodGet:
			list, err := ib.IMConversations(ctx, q.Get("filter"))
			return map[string]any{"conversations": list}, true, err
		case len(parts) == 1 && m == http.MethodPost:
			var req im.CreateConversationRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, true, err
			}
			res, err := ib.IMCreateConversation(ctx, req)
			return res, true, err
		case len(parts) == 3 && parts[2] == "members" && m == http.MethodPatch:
			var req im.UpdateMembersRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, true, err
			}
			res, err := ib.IMUpdateMembers(ctx, parts[1], req)
			return res, true, err
		case len(parts) == 3 && parts[2] == "messages" && m == http.MethodGet:
			limit, _ := strconv.Atoi(q.Get("limit"))
			if limit <= 0 {
				limit = 100
			}
			list, err := ib.IMMessages(ctx, parts[1], q.Get("lane"), q.Get("exchange_id"), limit)
			return map[string]any{"conv_id": parts[1], "messages": list}, true, err
		case len(parts) == 3 && parts[2] == "messages" && m == http.MethodPost:
			var req im.SendMessageRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, true, err
			}
			res, err := ib.IMSend(ctx, parts[1], req)
			return res, true, err
		case len(parts) == 3 && parts[2] == "read" && m == http.MethodPost:
			var req im.ReadReceiptRequest
			if err := decodeOptionalJSON(r, &req); err != nil {
				return nil, true, err
			}
			res, err := ib.IMMarkRead(ctx, parts[1], req.ReadSeq)
			return res, true, err
		case len(parts) == 3 && parts[2] == "share-collab" && m == http.MethodPost:
			var req IMShareCollabRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, true, err
			}
			res, err := ib.IMShareCollab(ctx, parts[1], req)
			return res, true, err
		}
	case "secretary":
		switch {
		case len(parts) == 1 && m == http.MethodGet:
			res, err := ib.IMSecretary(ctx)
			return res, true, err
		case len(parts) == 2 && parts[1] == "triage" && m == http.MethodPost:
			var req struct {
				ConvID string `json:"conv_id"`
			}
			_ = decodeOptionalJSON(r, &req)
			res, err := ib.IMRunTriage(ctx, req.ConvID)
			return res, true, err
		case len(parts) == 3 && parts[1] == "draft" && parts[2] == "send" && m == http.MethodPost:
			var req IMDraftActionRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, true, err
			}
			res, err := ib.IMSendDraft(ctx, req)
			return res, true, err
		case len(parts) == 3 && parts[1] == "draft" && parts[2] == "dismiss" && m == http.MethodPost:
			var req IMDraftActionRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, true, err
			}
			res, err := ib.IMDismissDraft(ctx, req.ConvID)
			return res, true, err
		case len(parts) == 2 && parts[1] == "busy" && m == http.MethodPost:
			var cfg im.BusyAutoReplyConfig
			if err := decodeJSON(r, &cfg); err != nil {
				return nil, true, err
			}
			res, err := ib.IMSetBusy(ctx, cfg)
			return res, true, err
		}
	case "liaison":
		switch {
		case len(parts) == 2 && parts[1] == "ask" && m == http.MethodPost:
			var req im.LiaisonAskRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, true, err
			}
			res, err := ib.IMLiaisonAsk(ctx, req)
			return res, true, err
		case len(parts) == 2 && parts[1] == "consults" && m == http.MethodGet:
			list, err := ib.IMLiaisonConsults(ctx)
			return map[string]any{"consults": list}, true, err
		case len(parts) == 4 && parts[1] == "consults" && parts[3] == "answer" && m == http.MethodPost:
			var req IMLiaisonConsultAnswerRequest
			if err := decodeJSON(r, &req); err != nil {
				return nil, true, err
			}
			res, err := ib.IMAnswerLiaisonConsult(ctx, parts[2], req.Answer)
			return res, true, err
		}
	}
	return nil, true, ErrNotFound("unknown IM endpoint: " + m + " " + path)
}
