package imbridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// SendCard sends an interactive card.
func (b *FeishuBridge) SendCard(ctx context.Context, receiveIDType, receiveID string, card any) SendResult {
	id, err := b.send(ctx, feishuTarget{idType: receiveIDType, id: receiveID}, "interactive", card)
	return resultOf(id, err)
}

// PatchCard replaces the content of a card the bot sent. The card must have
// been sent with update_multi, as textCard does. Repeating it is harmless.
func (b *FeishuBridge) PatchCard(ctx context.Context, messageID string, card any) error {
	raw, err := marshalPlain(card)
	if err != nil {
		return notSent(err)
	}
	return b.call(ctx, http.MethodPatch, "/open-apis/im/v1/messages/"+url.PathEscape(messageID),
		map[string]string{"content": string(raw)}, nil)
}

func feishuCard(elements ...any) map[string]any {
	return map[string]any{
		"config":   map[string]any{"wide_screen_mode": true, "update_multi": true},
		"elements": elements,
	}
}

func textCard(text string, final bool) map[string]any {
	md := map[string]any{"tag": "markdown", "content": feishuMarkdown(text)}
	if final {
		return feishuCard(md)
	}
	return feishuCard(md, map[string]any{"tag": "note", "elements": []any{
		map[string]string{"tag": "plain_text", "content": "⏳ 生成中… · Working…"},
	}})
}

// StreamCard opens a reply that grows in a card: Update patches it, at most
// once per interval, and Finish settles it.
func (b *FeishuBridge) StreamCard(receiveIDType, receiveID string) *Draft {
	return b.streamCard(feishuTarget{idType: receiveIDType, id: receiveID})
}

func (b *FeishuBridge) streamCard(t feishuTarget) *Draft {
	return newDraft(draftOps{
		create: func(ctx context.Context, text string, final bool) (string, error) {
			id, err := b.send(ctx, t, "interactive", textCard(text, final))
			if final && isRefused(err) {
				// A card has limits a post has not (tables, for one).
				r := b.sendMarkdown(ctx, t, text)
				return r.MessageID, r.Err
			}
			return id, err
		},
		edit: func(ctx context.Context, id, text string, final bool) error {
			return b.PatchCard(ctx, id, textCard(text, final))
		},
		remove: func(ctx context.Context, id string) error {
			return b.call(ctx, http.MethodDelete, "/open-apis/im/v1/messages/"+url.PathEscape(id), nil, nil)
		},
		split: func(text string) []string { return splitMarkdown(text, feishuPartBytes, byteWidth) },
		every: b.draftEvery,
	})
}

// OpenDraft implements DraftChannel.
func (b *FeishuBridge) OpenDraft(env InboundEnvelope) *Draft {
	if b.cfg.StreamingCards != nil && !*b.cfg.StreamingCards {
		return nil
	}
	return b.streamCard(feishuReplyTarget(env))
}

// SendApproval implements ApprovalChannel with a card with two buttons.
func (b *FeishuBridge) SendApproval(ctx context.Context, env InboundEnvelope, p ApprovalPrompt) SendResult {
	button := func(label, style string, d ApprovalDecision) any {
		return map[string]any{
			"tag": "button", "type": style,
			"text":  map[string]string{"tag": "plain_text", "content": label},
			"value": map[string]string{"approval": approvalData(p.ID, d)},
		}
	}
	card := feishuCard(
		map[string]string{"tag": "markdown", "content": approvalBody(p)},
		map[string]any{"tag": "action", "actions": []any{
			button("✅ 批准 Approve", "primary", ApprovalApproved),
			button("🚫 拒绝 Deny", "danger", ApprovalDenied),
		}},
	)
	id, err := b.send(ctx, feishuReplyTarget(env), "interactive", card)
	return resultOf(id, err)
}

// SettleApproval implements ApprovalChannel.
func (b *FeishuBridge) SettleApproval(ctx context.Context, _ InboundEnvelope, messageID string, p ApprovalPrompt, d ApprovalDecision) {
	_ = b.PatchCard(ctx, messageID, feishuCard(
		map[string]string{"tag": "markdown", "content": approvalBody(p) + "\n\n" + decisionLabel(d)}))
}

// cardAction answers a pressed button with the toast Feishu shows.
func (b *FeishuBridge) cardAction(ev feishuEventEnvelope, route feishuRoute) any {
	toast := func(kind, text string) any {
		return map[string]any{"toast": map[string]string{"type": kind, "content": text}}
	}
	var value struct {
		Approval string `json:"approval"`
	}
	_ = json.Unmarshal(ev.Event.Action.Value, &value)
	id, d, ok := parseApprovalData(value.Approval)
	if !ok {
		return map[string]any{}
	}
	msg, err := route.approve(ApprovalCallback{Platform: PlatformFeishu, AccountID: b.cfg.AppID,
		ChatID: ev.Event.Context.OpenChatID, MessageID: ev.Event.Context.OpenMessageID,
		SenderID: ev.Event.Operator.OpenID, PromptID: id, Decision: d})
	if err != nil {
		return toast("error", err.Error())
	}
	return toast("success", msg)
}
