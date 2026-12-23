package shell

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/applog"
	"agentlite/internal/botcoord"
	"agentlite/internal/botroster"
	"agentlite/internal/theme"
)

// ==================== MESSAGES BETWEEN BOTS ====================
//
// The pills in a chat are not messages of it: they are read back from the
// coordinator's calls and inbox, and placed among the messages by time. So
// they survive a reload, and no transcript has to remember them.

// botExchangeLimit is how many of the latest calls the chats show.
const botExchangeLimit = 500

// botExchanges returns the messages between Bots, oldest first. It reads the
// database only after the coordinator reported a change. UI thread.
func (s *Shell) botExchanges() []botcoord.Exchange {
	if s.botSvc == nil || s.botSvc.Coord == nil {
		return nil
	}
	bu := botUIExt(s)
	rev := s.botSvc.Coord.Revision()
	if bu.exchangesKnown && bu.exchangesRev == rev {
		return bu.exchanges
	}
	list, err := s.botSvc.Coord.ListExchanges(botExchangeLimit)
	if err != nil {
		applog.Error("bots", "list_exchanges", "err", err)
	} else {
		bu.exchanges = list
	}
	bu.exchangesKnown, bu.exchangesRev = true, rev
	return bu.exchanges
}

type botPillKind int

const (
	botPillSent     botPillKind = iota // this chat asked peer
	botPillReceived                    // peer answered this chat
	botPillAsked                       // peer asked this Bot, count times
)

// botPill is one notice in a timeline. self is the Bot of the chat.
type botPill struct {
	key   string
	kind  botPillKind
	self  string
	peer  string
	count int
	busy  bool // the call is still open
	at    time.Time
}

// botPillsFor picks the notices of one chat: what was sent from it and came
// back to it, and in a Bot's own chat also what other Bots asked it.
func botPillsFor(exchanges []botcoord.Exchange, sessionID, botID string, ownChat bool) []botPill {
	var out []botPill
	for _, x := range exchanges {
		p := botPill{key: x.ID, self: botID, count: 1, busy: x.Status == "open", at: time.UnixMilli(x.At)}
		here := normalizeSessID(x.OriginSession) == sessionID
		switch {
		case here && x.Kind != botcoord.ExchangeReply && x.FromBotID == botID:
			p.kind, p.peer = botPillSent, x.ToBotID
		case here && x.Kind == botcoord.ExchangeReply && x.ToBotID == botID:
			p.kind, p.peer = botPillReceived, x.FromBotID
		case ownChat && x.Kind != botcoord.ExchangeReply && x.ToBotID == botID:
			p.kind, p.peer = botPillAsked, x.FromBotID
		default:
			continue
		}
		out = append(out, p)
	}
	return out
}

// sessionBotPills returns the notices for rec's timeline.
func (s *Shell) sessionBotPills(rec *SessionRecord) []botPill {
	if s.botSvc == nil {
		return nil
	}
	if rec == nil || rec.Kind != "bot" || rec.BotID == "" {
		if rec != nil && rec.Kind == "bot_group" {
			return nil // the group's own ledger shows them
		}
		// Main, side chats and workbenches all act as the main Bot. What other
		// Bots asked it belongs in its own chat only.
		return botPillsFor(s.botExchanges(), s.activeSessID(), botroster.MainBotID, s.isMainSession())
	}
	return botPillsFor(s.botExchanges(), rec.ID, rec.BotID, true)
}

// chatTimelineItem is either a message or a notice.
type chatTimelineItem struct {
	msg  *message
	pill *botPill
}

// mergeBotPills places pills among msgs by time. Requests of one Bot in a row
// become one notice. When older messages are folded away, so are the pills
// from before the first one shown.
func mergeBotPills(msgs []*message, pills []botPill, folded bool, visible func(*message) bool) []chatTimelineItem {
	out := make([]chatTimelineItem, 0, len(msgs)+len(pills))
	var last *botPill // the notice right above, if nothing visible came after it
	flush := func(until time.Time) {
		for len(pills) > 0 && (until.IsZero() || pills[0].at.Before(until)) {
			p := pills[0]
			pills = pills[1:]
			if last != nil && p.kind == botPillAsked && last.kind == p.kind && last.peer == p.peer {
				last.count++
				last.busy = last.busy || p.busy
				continue
			}
			last = &p
			out = append(out, chatTimelineItem{pill: last})
		}
	}
	for _, m := range msgs {
		if m == nil {
			continue
		}
		if !m.createdAt.IsZero() {
			if folded {
				folded = false
				for len(pills) > 0 && pills[0].at.Before(m.createdAt) {
					pills = pills[1:]
				}
			}
			flush(m.createdAt)
		}
		out = append(out, chatTimelineItem{msg: m})
		if visible(m) {
			last = nil
		}
	}
	flush(time.Time{})
	return out
}

func (s *Shell) botPillText(p *botPill) (before, name string) {
	name = s.botProfileOrStub(p.peer).Name
	switch p.kind {
	case botPillSent:
		return s.tr("已发消息给", "Messaged"), name
	case botPillReceived:
		return s.tr("收到消息：", "Message from"), name
	}
	if p.count == 1 {
		return s.tr("1 条消息，来自", "1 message from"), name
	}
	return fmt.Sprintf(s.tr("%d 条消息，来自", "%d messages from"), p.count), name
}

// renderBotPill draws one centered notice that opens the exchange.
func (s *Shell) renderBotPill(p *botPill) {
	before, name := s.botPillText(p)
	motion := mascotStill
	if p.busy && p.kind != botPillReceived {
		motion = mascotWorking
	}
	self, peer := p.self, p.peer
	ui.Row().Key("bot-pill-"+p.key).Style(style.Width(style.Fill), style.Justify(style.Center)).Children(func() {
		ui.Row().Key("bot-pill-btn").Style(
			style.Padding(4, 12, 4, 12), style.Radius(999), style.Gap(6), style.Align(style.Center),
			style.MinWidth(0), style.Background(theme.SurfaceLow),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(before + " " + name).Children(func() {
			ui.Text(before).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true), style.NoShrink(true))
			s.mascotAvatar(s.botProfileOrStub(peer), 18, motion)
			ui.Text(name).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true), style.MinWidth(0))
		}).OnClick(func() { s.openBotInspector(self, peer) })
	})
}

// renderBotChatHeaderPill names the Bot at the top of its own chat. It opens
// the latest exchange, or the Bot's settings when there is none.
func (s *Shell) renderBotChatHeaderPill(rec *SessionRecord, pills []botPill) {
	if rec == nil || rec.Kind != "bot" || rec.BotID == "" {
		return
	}
	b := s.botProfileOrStub(rec.BotID)
	ui.Row().Key("bot-chat-head").Style(style.Width(style.Fill), style.Justify(style.Center)).Children(func() {
		ui.Row().Key("bot-chat-head-btn").Style(
			style.Padding(5, 14, 5, 6), style.Radius(999), style.Gap(8), style.Align(style.Center),
			style.MinWidth(0), style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(s.tr("Bot 信息：", "About Bot: ") + b.Name).Children(func() {
			s.mascotAvatar(b, 26, s.botMotion(b))
			ui.Text(b.Name).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true), style.MinWidth(0))
		}).OnClick(func() {
			if len(pills) > 0 {
				s.openBotInspector(b.ID, pills[len(pills)-1].peer)
				return
			}
			s.OpenBotSettings(b.ID)
		})
	})
}

// ==================== LATE RECEIPTS ====================

// receiptTurnTag opens a wire text that is not shown as something the user
// said, neither live nor after the history is read back.
const receiptTurnTag = "[Background Task inter-bot receipt]"

// takesReceipts reports whether receipts can be handed to sessionID itself.
func (s *Shell) takesReceipts(sessionID string) bool {
	rec := s.sessionByID(normalizeSessID(sessionID))
	return rec != nil && rec.Kind != "bot_group" && !isSyncedRec(rec)
}

// deliverLateReceipts hands over the results that arrived after the tool call
// that asked for them had stopped waiting: every chat that asked gets one turn
// with all of its results. What cannot start a turn now stays unread, and the
// next natural turn of that chat takes it. UI thread.
func (s *Shell) deliverLateReceipts(workID string) {
	if s.botSvc == nil || s.quitting || s.needsSetup() {
		return
	}
	items, err := s.botSvc.Coord.TakeInbox(workID, func(it botcoord.InboxItem) bool {
		if it.Kind != "result" || s.botSvc.SyncWaiting(it.CallID) {
			return false
		}
		if strings.HasPrefix(it.ReturnAddress, "room:") {
			return true // asked in a group, whose ledger already has the reply
		}
		origin := normalizeSessID(it.OriginSession)
		return s.botSvc.DeliversLate(it.CallID) && s.takesReceipts(origin) && !s.isSessionCompacting(origin)
	})
	if err != nil {
		applog.Error("bots", "late_receipts", "work", workID, "err", err)
		return
	}
	var order []string
	lines := map[string][]string{}
	for _, it := range items {
		if strings.HasPrefix(it.ReturnAddress, "room:") {
			continue
		}
		origin := normalizeSessID(it.OriginSession)
		if lines[origin] == nil {
			order = append(order, origin)
		}
		lines[origin] = append(lines[origin], s.receiptLine(it))
	}
	for _, origin := range order {
		applog.Info("bots", "late_receipts", "session", origin, "count", len(lines[origin]))
		s.startCallbackTurnLocked(origin, receiptTurnTag+"\n"+strings.Join(lines[origin], "\n")+
			"\n\n"+s.tr("以上是你之前委派、当时未等到的回执。请结合它继续之前的工作，并简要告诉用户结论。",
			"These are receipts of work you delegated earlier and stopped waiting for. Carry on with it and briefly tell the user the outcome."))
	}
}

// receiptLine is one result in the form the model reads.
func (s *Shell) receiptLine(it botcoord.InboxItem) string {
	from := it.FromBotID
	if b, ok := s.botSvc.Roster.Get(it.FromBotID, true); ok {
		from = fmt.Sprintf("%s (@%s)", b.Name, b.Handle)
	}
	var p struct {
		Status  string `json:"status"`
		Summary string `json:"result_summary"`
	}
	_ = json.Unmarshal([]byte(it.PayloadJSON), &p)
	return fmt.Sprintf("- [Delegation receipt %s from %s, %s]: %s", it.CallID, from, p.Status, strings.TrimSpace(p.Summary))
}
