package imbridge

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// In a group the bot answers only when spoken to (an @mention, a reply to it,
// a command naming it), and only in groups it was brought into by somebody it
// trusts. The rules for being spoken to follows deterministic delivery rules
// (server-go/internal/telegrambridge/group.go), without its answering to the
// bare name. MIT License, Copyright (c) 2025-2026 yetone.

type telegramEntity struct {
	Type   string        `json:"type"`
	Offset int           `json:"offset"` // UTF-16 units
	Length int           `json:"length"`
	User   *telegramUser `json:"user"`
}

// addressesBot reports whether a group message is meant for the bot.
func addressesBot(msg *telegramMessage, self TelegramBotInfo) bool {
	if self.ID == 0 {
		return false // not known who we are: not known to be meant
	}
	if r := msg.realReply(); r != nil && r.From != nil && r.From.ID == self.ID {
		return true
	}
	check := func(text string, ents []telegramEntity) bool {
		if len(ents) == 0 {
			return false
		}
		u := utf16.Encode([]rune(text))
		for _, e := range ents {
			if e.Type == "text_mention" && e.User != nil && e.User.ID == self.ID {
				return true
			}
			if e.Type != "mention" && e.Type != "bot_command" || self.Username == "" {
				continue
			}
			if e.Offset < 0 || e.Length <= 0 || e.Offset > len(u) || e.Length > len(u)-e.Offset {
				continue
			}
			s := string(utf16.Decode(u[e.Offset : e.Offset+e.Length]))
			if _, name, ok := strings.Cut(s, "@"); ok && strings.EqualFold(name, self.Username) {
				return true
			}
		}
		return false
	}
	return check(msg.Text, msg.Entities) || check(msg.Caption, msg.CaptionEntities)
}

// stripBotName takes "@bot" out of a message, so the agent and the commands
// see what was said to it.
func stripBotName(text, username string) string {
	if username == "" || !strings.Contains(text, "@") {
		return text
	}
	re := regexp.MustCompile(`(?i)@` + regexp.QuoteMeta(username) + `\b`)
	return strings.TrimSpace(reInlineSpaces.ReplaceAllString(re.ReplaceAllString(text, ""), " "))
}

func inviterKey(chatID int64) string { return "inviter:" + strconv.FormatInt(chatID, 10) }

// noteGroupMembership records who added the bot to a group. It reports
// whether msg was such a notice.
func noteGroupMembership(st *StateStore, msg *telegramMessage, self TelegramBotInfo) bool {
	if self.ID == 0 {
		return false
	}
	if msg.LeftMember != nil && msg.LeftMember.ID == self.ID {
		_ = st.SetMeta(inviterKey(msg.Chat.ID), "")
		return true
	}
	if !slices.ContainsFunc(msg.NewMembers, func(u telegramUser) bool { return u.ID == self.ID }) {
		return false
	}
	inviter := "unknown"
	if msg.From != nil {
		inviter = strconv.FormatInt(msg.From.ID, 10)
	}
	_ = st.SetMeta(inviterKey(msg.Chat.ID), inviter)
	return true
}

// groupGate decides on an admitted sender's group message.
func (b *TelegramBridge) groupGate(route tgRoute, m TelegramInboundMessage) bool {
	if !m.IsMention {
		return false
	}
	if slices.Contains(b.policy.Chats, strconv.FormatInt(m.ChatID, 10)) {
		return true // the group itself is listed
	}
	// A group joined before anyone kept track has no inviter; its sender was
	// admitted by name.
	inviter := route.state.Meta(inviterKey(m.ChatID))
	return inviter == "" || route.userAllowed(inviter)
}
