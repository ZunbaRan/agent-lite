package imbridge

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// EmailBridge is a mailbox to talk to the agent through. Only listed senders
// are read, machines never get an answer, and unless AutoReply is on, replies
// wait for ConfirmReply on the desktop.
type EmailBridge struct {
	cfg        EmailChannelConfig
	tls        func(host string) *tls.Config
	now        func() time.Time
	backoffMin time.Duration
	backoffMax time.Duration
	idleFor    time.Duration // between NOOPs
	pollEvery  time.Duration // without IDLE
	run        runner

	mu      sync.Mutex
	drafts  []EmailDraft
	onDraft func(EmailDraft)
}

// EmailDraft is a reply waiting to be confirmed. Drafts are in memory only.
type EmailDraft struct {
	ID      string    `json:"id"`
	To      string    `json:"to"`
	Subject string    `json:"subject"`
	Text    string    `json:"text"`
	At      time.Time `json:"at"`

	env InboundEnvelope
}

const maxEmailDrafts = 200

// NewEmailBridge returns the channel, not yet connected.
func NewEmailBridge(cfg EmailChannelConfig) *EmailBridge {
	cfg.Email = strings.ToLower(strings.TrimSpace(cfg.Email))
	cfg.IMAPHost, cfg.SMTPHost = strings.TrimSpace(cfg.IMAPHost), strings.TrimSpace(cfg.SMTPHost)
	cfg.IMAPPort, cfg.SMTPPort = cmp.Or(cfg.IMAPPort, 993), cmp.Or(cfg.SMTPPort, 465)
	cfg.Mailbox = cmp.Or(strings.TrimSpace(cfg.Mailbox), "INBOX")
	return &EmailBridge{cfg: cfg, now: time.Now,
		tls:        func(host string) *tls.Config { return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12} },
		backoffMin: 5 * time.Second, backoffMax: 5 * time.Minute, idleFor: 2 * time.Minute, pollEvery: 5 * time.Minute}
}

// Platform implements Channel.
func (b *EmailBridge) Platform() string { return PlatformEmail }

// Account implements Channel.
func (b *EmailBridge) Account() string { return b.cfg.Email }

// ChannelStatus implements Channel.
func (b *EmailBridge) ChannelStatus() ChannelStatus { return b.run.status(PlatformEmail, b.cfg.Email) }

// An address on an email proves little: nothing is approved by email.
func (b *EmailBridge) noRemoteApproval() {}

func (b *EmailBridge) check() error {
	if a, err := mail.ParseAddress(b.cfg.Email); err != nil || a.Address != b.cfg.Email {
		return errors.New("a valid email address is required")
	}
	if b.cfg.Password == "" || b.cfg.IMAPHost == "" || b.cfg.SMTPHost == "" {
		return errors.New("the email password, IMAP host and SMTP host are required")
	}
	return nil
}

func (b *EmailBridge) redact(err error) error { return redactError(err, b.cfg.Password) }

// TestConnection logs in to both servers.
func (b *EmailBridge) TestConnection(ctx context.Context) error {
	if err := b.check(); err != nil {
		return err
	}
	c, err := dialIMAP(ctx, b.cfg.IMAPHost, b.cfg.IMAPPort, b.cfg.Email, b.cfg.Password, b.tls(b.cfg.IMAPHost))
	if err != nil {
		return b.redact(err)
	}
	defer c.close()
	if _, _, err := c.selectBox(b.cfg.Mailbox); err != nil {
		return b.redact(err)
	}
	s, done, err := dialSMTP(ctx, b.cfg.SMTPHost, b.cfg.SMTPPort, b.cfg.Email, b.cfg.Password, b.tls(b.cfg.SMTPHost))
	if err != nil {
		return b.redact(err)
	}
	defer done()
	_ = s.Quit()
	return nil
}

// StartChannel implements Channel.
func (b *EmailBridge) StartChannel(ctx context.Context, sink Sink) error {
	if err := b.check(); err != nil {
		return err
	}
	st := sink.State(PlatformEmail, b.cfg.Email)
	b.run.start(ctx, func(ctx context.Context) {
		box := &emailBox{st: st}
		for failures := 0; ; {
			up, err := b.session(ctx, sink, box)
			if ctx.Err() != nil {
				return
			}
			b.run.set(false, b.redact(err))
			if up {
				failures = 0
			}
			failures++
			wait := expBackoff(failures, b.backoffMin, b.backoffMax)
			if errors.Is(err, errMailAuth) {
				wait = b.backoffMax
			}
			if !sleepContext(ctx, wait) {
				return
			}
		}
	})
	return nil
}

// Close implements Channel.
func (b *EmailBridge) Close() error {
	b.run.stop()
	return nil
}

// ---------- Receiving ----------

// emailBox is where reading stands. It outlives a connection, so one that
// drops while a message is being handled does not fetch it twice.
type emailBox struct {
	st       *StateStore
	validity uint64
	last     uint64 // the highest UID taken
	commits  *orderedCommitter
}

const emailCursor = "uid" // "<UIDVALIDITY>:<UID>"

// open puts the box at a mailbox. Old mail is not read: a mailbox seen for
// the first time, or rebuilt by the server, starts at its end.
func (x *emailBox) open(validity, end uint64) error {
	if x.commits != nil && x.validity == validity {
		return nil
	}
	if x.commits != nil {
		x.commits.Retire()
	}
	x.validity = validity
	x.commits = &orderedCommitter{commit: func(v string) { _ = x.st.SetCursor(emailCursor, v) }}
	v, u, _ := strings.Cut(x.st.Cursor(emailCursor), ":")
	saved, err := strconv.ParseUint(u, 10, 32)
	if err == nil && v == strconv.FormatUint(validity, 10) {
		x.last = saved
		return nil
	}
	x.last = end
	return x.st.SetCursor(emailCursor, x.cursor(end))
}

func (x *emailBox) cursor(uid uint64) string {
	return strconv.FormatUint(x.validity, 10) + ":" + strconv.FormatUint(uid, 10)
}

func (b *EmailBridge) session(ctx context.Context, sink Sink, box *emailBox) (up bool, err error) {
	c, err := dialIMAP(ctx, b.cfg.IMAPHost, b.cfg.IMAPPort, b.cfg.Email, b.cfg.Password, b.tls(b.cfg.IMAPHost))
	if err != nil {
		return false, err
	}
	defer c.close()
	validity, end, err := c.selectBox(b.cfg.Mailbox)
	if err != nil {
		return false, err
	}
	if err := box.open(validity, end); err != nil {
		return false, err
	}
	b.run.set(true, nil)
	for checked := (time.Time{}); ; {
		if c.news || checked.IsZero() || time.Since(checked) >= b.pollEvery {
			c.news, checked = false, time.Now()
			uids, err := c.newer(box.last)
			if err != nil {
				return true, err
			}
			for _, uid := range uids {
				raw, whole, err := c.fetch(uid)
				if err != nil {
					return true, err
				}
				box.last = uid
				b.receive(raw, whole, uid, box, sink)
			}
			continue // more may have come meanwhile
		}
		if c.caps["IDLE"] {
			err = c.idle(b.idleFor)
		} else if !sleepContext(ctx, min(b.idleFor, b.pollEvery)) {
			return true, ctx.Err()
		}
		if err == nil && !c.news {
			_, err = c.cmd("NOOP")
		}
		if err != nil {
			return true, err
		}
	}
}

func (b *EmailBridge) receive(raw []byte, whole bool, uid uint64, box *emailBox, sink Sink) {
	done := box.commits.Begin(box.cursor(uid))
	m, err := parseEmail(raw)
	if raw == nil || err != nil || m.automatic(b.cfg.Email) != "" || m.authentication() == "fail" {
		done(true)
		return
	}
	reply, quoted := splitEmailReply(m.text)
	if !whole {
		reply = "[This email is over the size limit; only its subject was read.]"
	}
	id := cmp.Or(m.messageID, "<uid-"+strings.ReplaceAll(box.cursor(uid), ":", "-")+"@"+b.cfg.IMAPHost+">")
	root := id
	if len(m.references) > 0 {
		root = m.references[0]
	} else if m.subject != "" {
		reply = strings.TrimSpace("Subject: " + m.subject + "\n\n" + reply)
	}
	if reply == "" && len(m.files) == 0 {
		done(true)
		return
	}
	env := InboundEnvelope{
		Platform: PlatformEmail, AccountID: b.cfg.Email, ChatID: m.from, ThreadID: root, MessageID: id,
		SenderID: m.from, SenderName: m.fromName, Text: reply, QuoteText: cutRunes(quoted, 4000),
		Attachments: m.files, ReceivedAt: m.date,
		RawMeta: map[string]string{"subject": m.subject, "message_id": m.messageID,
			"references": strings.Join(m.references, " "), "sender_authentication": cmp.Or(m.authentication(), "none")},
	}
	sink.Deliver(Delivery{Envelope: env, Done: done})
}

// ---------- Sending ----------

// SendReply implements Channel. With AutoReply off the reply becomes a draft
// and counts as sent; ConfirmReply sends it.
func (b *EmailBridge) SendReply(ctx context.Context, env InboundEnvelope, text string) SendResult {
	if b.cfg.AutoReply {
		return b.deliver(ctx, env, text)
	}
	d := EmailDraft{ID: uuid.NewString(), To: env.ChatID, Subject: replySubject(env.RawMeta["subject"]), Text: text, At: b.now(), env: env}
	b.mu.Lock()
	b.drafts = append(b.drafts, d)
	if n := len(b.drafts) - maxEmailDrafts; n > 0 {
		b.drafts = b.drafts[n:]
	}
	tell := b.onDraft
	b.mu.Unlock()
	if tell != nil {
		tell(d)
	}
	return sentResult("draft:" + d.ID)
}

// OnDraft sets who is told of a new draft.
func (b *EmailBridge) OnDraft(f func(EmailDraft)) {
	b.mu.Lock()
	b.onDraft = f
	b.mu.Unlock()
}

// PendingReplies lists the drafts, oldest first.
func (b *EmailBridge) PendingReplies() []EmailDraft {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.drafts)
}

func (b *EmailBridge) takeDraft(id string) (EmailDraft, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.IndexFunc(b.drafts, func(d EmailDraft) bool { return d.ID == id })
	if i < 0 {
		return EmailDraft{}, false
	}
	d := b.drafts[i]
	b.drafts = slices.Delete(b.drafts, i, i+1)
	return d, true
}

// DiscardReply drops a draft.
func (b *EmailBridge) DiscardReply(id string) bool {
	_, ok := b.takeDraft(id)
	return ok
}

// ConfirmReply sends a draft, with text in place of its own when not empty.
// A draft that certainly did not go out is kept.
func (b *EmailBridge) ConfirmReply(ctx context.Context, id, text string) SendResult {
	d, ok := b.takeDraft(id)
	if !ok {
		return failedResult(notSent(errors.New("this draft is gone")))
	}
	r := b.deliver(ctx, d.env, cmp.Or(strings.TrimSpace(text), d.Text))
	if r.Outcome == SendOutcomeFailed {
		b.mu.Lock()
		b.drafts = append(b.drafts, d)
		b.mu.Unlock()
	}
	return r
}

func (b *EmailBridge) deliver(ctx context.Context, env InboundEnvelope, text string) SendResult {
	id, raw, err := b.compose(env, text)
	if err != nil {
		return failedResult(notSent(err))
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	c, done, err := dialSMTP(ctx, b.cfg.SMTPHost, b.cfg.SMTPPort, b.cfg.Email, b.cfg.Password, b.tls(b.cfg.SMTPHost))
	if err != nil {
		return failedResult(b.redact(notSent(err)))
	}
	defer done()
	fail := func(err error) SendResult { return failedResult(b.redact(notSent(fmt.Errorf("SMTP: %w", err)))) }
	if err := c.Mail(b.cfg.Email); err != nil {
		return fail(err)
	}
	if err := c.Rcpt(env.ChatID); err != nil {
		return fail(err)
	}
	w, err := c.Data()
	if err != nil {
		return fail(err)
	}
	if _, err := w.Write(raw); err != nil {
		return fail(err) // without the final dot nothing is accepted
	}
	if err := w.Close(); err != nil {
		var pe *textproto.Error
		if errors.As(err, &pe) {
			return fail(err)
		}
		// The whole message is out and the answer was lost.
		return SendResult{Outcome: SendOutcomeUnknown, MessageID: id, Err: b.redact(fmt.Errorf("SMTP: %w", err))}
	}
	_ = c.Quit()
	return sentResult(id)
}

func replySubject(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	l := strings.ToLower(s)
	for _, p := range []string{"re:", "re：", "回复:", "回复：", "回覆:", "回覆：", "答复:", "答复："} {
		if strings.HasPrefix(l, p) {
			return s
		}
	}
	return strings.TrimSpace("Re: " + cmp.Or(s, "(no subject)"))
}

// compose writes the reply to env. Header values are single lines however
// the message answered was made: subjects are re-encoded and ids matched.
func (b *EmailBridge) compose(env InboundEnvelope, text string) (id string, raw []byte, err error) {
	to, err := mail.ParseAddress(env.ChatID)
	if err != nil {
		return "", nil, errors.New("unusable recipient address")
	}
	text = markdownToPlain(text)
	if text == "" {
		return "", nil, errors.New("the message is empty")
	}
	_, domain, _ := strings.Cut(b.cfg.Email, "@")
	var rnd [16]byte
	_, _ = rand.Read(rnd[:])
	id = "<" + hex.EncodeToString(rnd[:]) + "@" + domain + ">"

	var out bytes.Buffer
	head := func(k, v string) { out.WriteString(k + ": " + v + "\r\n") }
	head("From", (&mail.Address{Name: strings.Join(strings.Fields(b.cfg.DisplayName), " "), Address: b.cfg.Email}).String())
	head("To", (&mail.Address{Address: to.Address}).String())
	head("Subject", strings.ReplaceAll(mime.BEncoding.Encode("utf-8", replySubject(env.RawMeta["subject"])), "?= =?", "?=\r\n =?"))
	head("Date", b.now().Format(time.RFC1123Z))
	head("Message-ID", id)
	refs := reMessageID.FindAllString(env.RawMeta["references"], 200)
	if parent := reMessageID.FindString(env.RawMeta["message_id"]); parent != "" {
		head("In-Reply-To", parent)
		if !slices.Contains(refs, parent) {
			refs = append(refs, parent)
		}
	}
	if len(refs) > 0 {
		head("References", strings.Join(refs, "\r\n "))
	}
	// So that no other machine answers, and ours never answers itself.
	head("Auto-Submitted", "auto-replied")
	head("X-Auto-Response-Suppress", "All")
	head("X-Loop", b.cfg.Email)
	head("MIME-Version", "1.0")
	head("Content-Type", `text/plain; charset="utf-8"`)
	head("Content-Transfer-Encoding", "quoted-printable")
	out.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&out)
	_, _ = qp.Write([]byte(strings.ReplaceAll(text, "\n", "\r\n") + "\r\n"))
	_ = qp.Close()
	return id, out.Bytes(), nil
}
