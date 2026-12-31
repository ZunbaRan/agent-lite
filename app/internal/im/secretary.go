package im

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The Whisper Secretary reads what the user has not read yet and whispers a
// summary and a suggested reply. Everything in this file stays in
// im_client.db: nothing here makes a request to a host, and no draft is ever
// put in the outbox. Only the user sends.

const secretarySchema = `
CREATE TABLE IF NOT EXISTS whisper_drafts (
  conv_id      TEXT PRIMARY KEY,
  category     TEXT NOT NULL,
  summary      TEXT NOT NULL,
  draft_reply  TEXT NOT NULL DEFAULT '',
  missing_fact TEXT NOT NULL DEFAULT '',
  based_on_seq INTEGER NOT NULL,
  dismissed    INTEGER NOT NULL DEFAULT 0,
  updated_at   INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS triage_state (    -- apart from the read cursor: triage is not reading
  conv_id     TEXT PRIMARY KEY,
  triaged_seq INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS secretary_config (
  key TEXT PRIMARY KEY, json TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS liaison_consults (
  exchange_id TEXT PRIMARY KEY, json TEXT NOT NULL, created_at INTEGER NOT NULL
);`

// triageBatch is how many unread messages one triage looks at.
const triageBatch = 50

// SetTriageDraftFunc sets the model call behind RunTriage. Without one,
// RunTriage writes a plain summary and no suggested reply.
func (s *Service) SetTriageDraftFunc(fn TriageDraftFunc) {
	s.mu.Lock()
	s.draft = fn
	s.mu.Unlock()
}

// ---------- L0: which messages are worth a model call ----------

var trivialAcks = map[string]bool{
	"ok": true, "okay": true, "okok": true, "k": true, "kk": true, "got it": true, "thanks": true, "thank you": true, "thx": true,
	"好": true, "好的": true, "好滴": true, "好嘞": true, "好哒": true, "收到": true, "了解": true, "明白": true, "知道了": true, "行": true, "可以": true,
	"嗯": true, "嗯嗯": true, "哦": true, "哈哈": true, "谢谢": true, "辛苦了": true, "👍": true, "👌": true, "🙏": true, "[pass]": true,
}

var decideWords = []string{
	"几点", "什么时候", "明天", "后天", "今晚", "下周", "开会", "会议", "有空", "方便吗", "确认", "审批", "批准", "同意", "决定", "截止", "尽快",
	"meeting", "schedule", "tomorrow", "deadline", "approve", "approval", "confirm", "decide", "asap",
}

var actionWords = []string{
	"麻烦", "帮忙", "帮我", "请你", "请看", "看一下", "回复", "紧急",
	"please", "could you", "can you", "urgent", "review", "let me know",
}

func containsAny(text string, words []string) bool {
	for _, w := range words {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

// mentionsHandle reports whether msg mentions @handle, and not merely a
// longer handle that begins with it.
func mentionsHandle(msg Message, handle string) bool {
	h := normHandle(handle)
	if h == "" {
		return false
	}
	for _, m := range msg.Mentions {
		if normHandle(m) == h {
			return true
		}
	}
	rest := strings.ToLower(msg.Body)
	for {
		_, after, ok := strings.Cut(rest, "@"+h)
		if !ok {
			return false
		}
		if after == "" || !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789_", rune(after[0])) {
			return true
		}
		rest = after
	}
}

// ShouldFlagMessageL0 decides, with fixed rules and no model, whether a
// message deserves the secretary's attention.
func ShouldFlagMessageL0(conv Conversation, msg Message, selfUID, selfPersonID, selfHandle, focusedConvID string) bool {
	switch {
	case conv.Muted, conv.ID != "" && conv.ID == focusedConvID:
		return false
	case selfUID != "" && msg.SenderUID == selfUID, selfPersonID != "" && msg.SenderPersonID == selfPersonID:
		return false
	case msg.Lane != LaneChat, msg.Kind == MsgSystem:
		return false
	}
	text := strings.ToLower(strings.TrimSpace(msg.Body))
	if strings.HasPrefix(text, "[pass]") {
		return false
	}
	if msg.Collab != nil || msg.Kind == MsgCollabCard {
		return true
	}
	if trivialAcks[strings.TrimRight(text, " .!~。！～")] {
		return false
	}
	return conv.Kind == ConvDM || mentionsHandle(msg, selfHandle) || strings.ContainsAny(text, "?？") ||
		containsAny(text, decideWords) || containsAny(text, actionWords)
}

// ---------- L1/L2: the triage run ----------

// RunTriage looks at the messages of a conversation (of every conversation
// when convID is "") that are neither read nor triaged yet. When one of them
// passes the L0 filter, the whole batch goes to the TriageDraftFunc in one
// call and the answer becomes the conversation's draft. If the call fails,
// the messages stay untriaged and the next run tries again.
func (s *Service) RunTriage(ctx context.Context, convID string) (SecretarySnapshot, error) {
	s.triageMu.Lock()
	saved, err := s.runTriage(ctx, convID)
	s.triageMu.Unlock()
	if saved {
		s.changed() // not under the lock: the callback may triage too
	}
	snap, serr := s.GetSecretarySnapshot()
	return snap, errors.Join(err, serr)
}

func (s *Service) runTriage(ctx context.Context, convID string) (saved bool, err error) {
	var convs []Conversation
	if convID == "" {
		list, err := s.ListConversations("all")
		if err != nil {
			return false, err
		}
		convs = list
	} else {
		c, ok, err := s.GetConversation(convID)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, fmt.Errorf("im: no such conversation: %s", convID)
		}
		convs = []Conversation{c}
	}
	var errs []error
	for _, c := range convs {
		wrote, err := s.triage(ctx, c)
		if err != nil {
			errs = append(errs, fmt.Errorf("triage %s: %w", c.ID, err))
		}
		saved = saved || wrote
	}
	return saved, errors.Join(errs...)
}

// triage handles one conversation. saved reports whether it wrote a draft.
func (s *Service) triage(ctx context.Context, conv Conversation) (saved bool, err error) {
	var triaged int64
	err = s.db.QueryRow(`SELECT triaged_seq FROM triage_state WHERE conv_id = ?`, conv.ID).Scan(&triaged)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	// The latest messages, newest first. Those after conv.LastSeq arrived
	// since conv was read; the next run has them.
	msgs, err := collect(s.db, scanJSON[Message], `SELECT json FROM local_messages
		WHERE conv_id = ? AND lane = 'chat' AND seq > ? AND seq <= ? ORDER BY seq DESC LIMIT ?`,
		conv.ID, max(triaged, conv.ReadSeq), conv.LastSeq, triageBatch)
	if err != nil || len(msgs) == 0 {
		return false, err
	}
	seen := msgs[0].Seq

	h, _ := s.host(conv.HomeServerID)
	s.mu.Lock()
	self, focused, fn := s.self, s.focused, s.draft
	s.mu.Unlock()
	handle := h.Handle
	if handle == "" {
		handle = self.Handle
	}
	var unread, flagged []Message // oldest first
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if h.UID == "" || m.SenderUID != h.UID {
			unread = append(unread, m)
		}
		if ShouldFlagMessageL0(conv, m, h.UID, self.PersonID, handle, focused) {
			flagged = append(flagged, m)
		}
	}
	if len(flagged) > 0 {
		d := fallbackDraft(conv, flagged, handle)
		if fn != nil {
			category, summary, reply, missing, err := fn(ctx, conv, unread)
			if err != nil {
				return false, err
			}
			if category == TriageDecide || category == TriageReply || category == TriageFYI {
				d.Category = category
			}
			if summary = strings.TrimSpace(summary); summary != "" {
				d.Summary = summary
			}
			d.DraftReply, d.MissingFact = strings.TrimSpace(reply), strings.TrimSpace(missing)
		}
		if err := s.saveDraft(d); err != nil {
			return false, err
		}
		saved = true
	}
	_, err = s.db.Exec(`INSERT INTO triage_state (conv_id, triaged_seq) VALUES (?, ?)
		ON CONFLICT (conv_id) DO UPDATE SET triaged_seq = MAX(triaged_seq, excluded.triaged_seq)`, conv.ID, seen)
	return saved, err
}

// fallbackDraft summarizes without a model: the last message that matters
// and how many more there are.
func fallbackDraft(conv Conversation, flagged []Message, selfHandle string) WhisperDraft {
	d := WhisperDraft{ConvID: conv.ID, Category: TriageFYI, BasedOnSeq: conv.LastSeq}
	for _, m := range flagged {
		text := strings.ToLower(m.Body)
		if containsAny(text, decideWords) {
			d.Category = TriageDecide
			break
		}
		if conv.Kind == ConvDM || mentionsHandle(m, selfHandle) || strings.ContainsAny(text, "?？") || containsAny(text, actionWords) {
			d.Category = TriageReply
		}
	}
	last := flagged[len(flagged)-1]
	text := strings.Join(strings.Fields(last.Body), " ")
	if text == "" && last.Collab != nil {
		text = "[" + last.Collab.Title + "]"
	}
	if r := []rune(text); len(r) > 80 {
		text = string(r[:80]) + "…"
	}
	d.Summary = last.SenderName + ": " + text
	if n := len(flagged) - 1; n > 0 {
		d.Summary += fmt.Sprintf(" (+%d)", n)
	}
	return d
}

// ---------- Drafts ----------

const draftQuery = `SELECT d.conv_id, d.category, d.summary, d.draft_reply, d.missing_fact, d.based_on_seq, d.dismissed, d.updated_at,
	COALESCE(json_extract(c.json, '$.title'), ''), COALESCE(json_extract(c.json, '$.last_seq'), 0)
	FROM whisper_drafts d LEFT JOIN local_conversations c ON c.conv_id = d.conv_id `

// scanDraft reads a row of draftQuery. Outdated is worked out here, never
// stored: the conversation moves on without the draft.
func scanDraft(r *sql.Rows) (d WhisperDraft, err error) {
	var updated, lastSeq int64
	err = r.Scan(&d.ConvID, &d.Category, &d.Summary, &d.DraftReply, &d.MissingFact, &d.BasedOnSeq, &d.Dismissed, &updated, &d.ConvTitle, &lastSeq)
	d.UpdatedAt, d.Outdated = fromMilli(updated), lastSeq > d.BasedOnSeq
	return d, err
}

// GetSecretarySnapshot returns the drafts that were not dismissed, the
// newest first, with the count of each category.
func (s *Service) GetSecretarySnapshot() (SecretarySnapshot, error) {
	snap := SecretarySnapshot{Busy: s.GetBusyConfig()}
	var err error
	if snap.Items, err = collect(s.db, scanDraft, draftQuery+`WHERE d.dismissed = 0 ORDER BY d.updated_at DESC, d.conv_id`); err != nil {
		return snap, err
	}
	for _, d := range snap.Items {
		switch d.Category {
		case TriageDecide:
			snap.DecideCount++
		case TriageReply:
			snap.ReplyCount++
		default:
			snap.FYICount++
		}
	}
	if len(snap.Items) > 0 {
		snap.UpdatedAt = snap.Items[0].UpdatedAt
	}
	return snap, nil
}

// GetWhisperDraft returns the draft of a conversation, dismissed or not.
func (s *Service) GetWhisperDraft(convID string) (WhisperDraft, bool, error) {
	list, err := collect(s.db, scanDraft, draftQuery+`WHERE d.conv_id = ?`, convID)
	if err != nil || len(list) == 0 {
		return WhisperDraft{}, false, err
	}
	return list[0], true, nil
}

// SaveWhisperDraft stores a conversation's draft. A draft based on less of
// the conversation than the stored one came too late and is dropped.
func (s *Service) SaveWhisperDraft(d WhisperDraft) error {
	if err := s.saveDraft(d); err != nil {
		return err
	}
	s.changed()
	return nil
}

func (s *Service) saveDraft(d WhisperDraft) error {
	if strings.TrimSpace(d.ConvID) == "" {
		return errors.New("im: a draft needs its conversation")
	}
	switch d.Category {
	case TriageDecide, TriageReply, TriageFYI:
	case "":
		d.Category = TriageReply
	default:
		return fmt.Errorf("im: unknown triage category %q", d.Category)
	}
	_, err := s.db.Exec(`INSERT INTO whisper_drafts (conv_id, category, summary, draft_reply, missing_fact, based_on_seq, dismissed, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (conv_id) DO UPDATE SET category = excluded.category, summary = excluded.summary, draft_reply = excluded.draft_reply,
			missing_fact = excluded.missing_fact, based_on_seq = excluded.based_on_seq, dismissed = excluded.dismissed, updated_at = excluded.updated_at
		WHERE excluded.based_on_seq >= based_on_seq`,
		d.ConvID, d.Category, d.Summary, d.DraftReply, d.MissingFact, d.BasedOnSeq, d.Dismissed, time.Now().UnixMilli())
	return err
}

// DismissWhisperDraft hides a draft until something new is triaged.
func (s *Service) DismissWhisperDraft(convID string) error {
	if _, err := s.db.Exec(`UPDATE whisper_drafts SET dismissed = 1 WHERE conv_id = ?`, convID); err != nil {
		return err
	}
	s.changed()
	return nil
}

// ---------- Busy ----------

// SetBusyConfig stores the away settings.
func (s *Service) SetBusyConfig(cfg BusyAutoReplyConfig) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(`INSERT INTO secretary_config (key, json) VALUES ('busy', ?)
		ON CONFLICT (key) DO UPDATE SET json = excluded.json`, string(raw)); err != nil {
		return err
	}
	s.changed()
	return nil
}

// GetBusyConfig returns the away settings. They switch themselves off at
// Until. Settings that cannot be read count as off: nobody is answered
// automatically by mistake.
func (s *Service) GetBusyConfig() BusyAutoReplyConfig {
	var raw string
	var cfg BusyAutoReplyConfig
	if err := s.db.QueryRow(`SELECT json FROM secretary_config WHERE key = 'busy'`).Scan(&raw); err != nil {
		return cfg
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return BusyAutoReplyConfig{}
	}
	if !cfg.Until.IsZero() && time.Now().After(cfg.Until) {
		cfg.Enabled = false
	}
	return cfg
}

// ---------- Liaison consults ----------

// PutLiaisonConsult queues a question of the user's own liaison. An exchange
// has one open question: a new one replaces it.
func (s *Service) PutLiaisonConsult(p LiaisonConsultPrompt) error {
	if strings.TrimSpace(p.ExchangeID) == "" {
		return errors.New("im: a consult needs its exchange")
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(`INSERT INTO liaison_consults (exchange_id, json, created_at) VALUES (?, ?, ?)
		ON CONFLICT (exchange_id) DO UPDATE SET json = excluded.json, created_at = excluded.created_at`,
		p.ExchangeID, string(raw), p.CreatedAt.UnixMilli()); err != nil {
		return err
	}
	s.changed()
	return nil
}

// ListLiaisonConsults returns the open questions, the oldest first.
func (s *Service) ListLiaisonConsults() ([]LiaisonConsultPrompt, error) {
	return collect(s.db, scanJSON[LiaisonConsultPrompt], `SELECT json FROM liaison_consults ORDER BY created_at, exchange_id`)
}

// DeleteLiaisonConsult removes the question of an exchange.
func (s *Service) DeleteLiaisonConsult(exchangeID string) error {
	if _, err := s.db.Exec(`DELETE FROM liaison_consults WHERE exchange_id = ?`, exchangeID); err != nil {
		return err
	}
	s.changed()
	return nil
}
