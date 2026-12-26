package imbridge

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSplitEmailReply(t *testing.T) {
	for name, c := range map[string]struct{ in, reply, quoted string }{
		"plain":   {"Just this.\n\nReally.", "Just this.\n\nReally.", ""},
		"gmail":   {"Yes.\n\nOn Mon, Jan 5, 2026 at 3:04 PM Ann <ann@e.com> wrote:\n> Shall we?\n>> Older", "Yes.", "Shall we?\nOlder"},
		"wrapped": {"Yes.\n\nOn Mon, Jan 5, 2026 at 3:04 PM A Very Long Name\n<ann@example.com> wrote:\n\n> Shall we?", "Yes.", "Shall we?"},
		"chinese": {"好的\n\n在 2026年1月5日 15:04，小安 <an@e.com> 写道：\n> 可以吗？", "好的", "可以吗？"},
		"netease": {"收到\n\n---- 回复的原邮件 ----\n发件人: a@e.com\n正文", "收到", "发件人: a@e.com\n正文"},
		"outlook": {"Agreed.\n\n________________________________\nFrom: Ann <a@e.com>\nSent: Monday\nTo: Me\nSubject: Plan\n\nThe plan.", "Agreed.", "From: Ann <a@e.com>\nSent: Monday\nTo: Me\nSubject: Plan\n\nThe plan."},
		"outlook zh": {"同意\n\n发件人: 小安\n发送时间: 周一\n收件人: 我\n主题: 计划\n\n计划如下", "同意",
			"发件人: 小安\n发送时间: 周一\n收件人: 我\n主题: 计划\n\n计划如下"},
		"original": {"OK\n-----Original Message-----\nold", "OK", "old"},
		"below":    {"On Mon, Jan 5, 2026, Ann wrote:\n> Question?\n\nMy answer below.", "My answer below.", "Question?"},
		"inline": {"On Mon, Jan 5, 2026, Ann wrote:\n> One?\nYes.\n> Two?\nNo.",
			"Yes.\n> Two?\nNo.", "One?"},
		"signature": {"Done.\n-- \nAnn\nCEO", "Done.", ""},
		"phone":     {"Done.\n\nSent from my iPhone", "Done.", ""},
		"phone zh":  {"好\n\n发自我的 iPhone", "好", ""},
		"forward": {"Please sum up:\n\n---------- Forwarded message ---------\nFrom: Bob <b@e.com>\nDate: Mon\nSubject: Report\nTo: Ann\n\nNumbers.",
			"Please sum up:\n\n---------- Forwarded message ---------\nFrom: Bob <b@e.com>\nDate: Mon\nSubject: Report\nTo: Ann\n\nNumbers.", ""},
		"mid quote":  {"You said\n> this\nbut I disagree.", "You said\n> this\nbut I disagree.", ""},
		"a sentence": {"On second thought, this is what I wrote:\nfoo", "On second thought, this is what I wrote:\nfoo", ""},
		"from line":  {"From: here to there\nit is far.", "From: here to there\nit is far.", ""},
	} {
		reply, quoted := splitEmailReply(strings.ReplaceAll(c.in, "\n", "\r\n"))
		if reply != c.reply || quoted != c.quoted {
			t.Errorf("%s\nreply  %q\nwant   %q\nquoted %q\nwant   %q", name, reply, c.reply, quoted, c.quoted)
		}
	}
}

func rawMail(headers, body string) []byte {
	return []byte(strings.ReplaceAll(headers+"\n\n"+body, "\n", "\r\n"))
}

func TestParseEmail(t *testing.T) {
	m, err := parseEmail(rawMail(`From: =?gb2312?B?0KGwsg==?= <An@E.com>
Subject: =?utf-8?B?5L2g5aW9?= there
Message-ID: <m3@e.com>
In-Reply-To: <m2@e.com>
References: <m1@e.com>
Content-Type: multipart/mixed; boundary=B`, `--B
Content-Type: multipart/alternative; boundary=C

--C
Content-Type: text/plain; charset=gbk
Content-Transfer-Encoding: base64

xOO6ww==
--C
Content-Type: text/html

<b>other</b>
--C--
--B
Content-Type: application/pdf; name="x"
Content-Disposition: attachment; filename="../=?utf-8?B?6K6h5YiS?=.pdf"
Content-Transfer-Encoding: base64

UERG
--B--`))
	if err != nil {
		t.Fatal(err)
	}
	if m.from != "an@e.com" || m.fromName != "小安" || m.subject != "你好 there" || strings.TrimSpace(m.text) != "你好" {
		t.Fatalf("%+v", m)
	}
	if !slices.Equal(m.references, []string{"<m1@e.com>", "<m2@e.com>"}) {
		t.Fatalf("references %q", m.references)
	}
	if len(m.files) != 1 || string(m.files[0].Data) != "PDF" || strings.ContainsAny(m.files[0].Name, "/\\") || !strings.Contains(m.files[0].Name, "计划") {
		t.Fatalf("files %+v", m.files)
	}
	for name, h := range map[string]string{
		"two authors":  "From: a@e.com, b@e.com",
		"two headers":  "From: a@e.com\nFrom: b@e.com",
		"no author":    "Subject: x",
		"not an email": "nonsense",
	} {
		if _, err := parseEmail(rawMail(h, "x")); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHTMLToText(t *testing.T) {
	got := htmlToText(`<html><head><style>p{}</style><title>t</title></head><body><p>Hi <b>there</b>,&nbsp;you</p>
<ul><li>one</li><li>two</li></ul><script>x()</script><a href="https://e.com/x">link</a><br>next
<blockquote><div>quoted</div></blockquote></body></html>`)
	want := "Hi there, you\n\n- one\n- two\nlink (https://e.com/x)\nnext\n> quoted"
	if strings.ReplaceAll(got, "\u00a0", " ") != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestEmailMachinesAndForgeries(t *testing.T) {
	for h, drop := range map[string]bool{
		"":                             false,
		"Auto-Submitted: no":           false,
		"Auto-Submitted: auto-replied": true,
		"Auto-Submitted: auto-generated; owner=x":  true,
		"Precedence: bulk":                         true,
		"Precedence: List":                         true,
		"X-Loop: anything":                         true,
		"X-Autoreply: yes":                         true,
		"List-Unsubscribe: <mailto:x@e.com>":       true,
		"Return-Path: <>":                          true,
		"Content-Type: multipart/report":           true,
		"Return-Path: <ann@e.com>\nPrecedence: hi": false,
	} {
		m, err := parseEmail(rawMail(strings.TrimSpace("From: ann@e.com\n"+h), "x"))
		if err != nil || (m.automatic("bot@e.com") != "") != drop {
			t.Errorf("%q: %q, %v", h, m.automatic("bot@e.com"), err)
		}
	}
	for _, from := range []string{"Bot <BOT@e.com>", "MAILER-DAEMON@e.com", "no-reply@e.com"} {
		if m, _ := parseEmail(rawMail("From: "+from, "x")); m.automatic("bot@e.com") == "" {
			t.Errorf("%s would be answered", from)
		}
	}
	for h, want := range map[string]string{
		"X: y": "",
		"Authentication-Results: mx; dmarc=pass header.from=e.com":             "pass",
		"Authentication-Results: mx; spf=pass; dkim=pass; dmarc=fail (p=none)": "fail",
		"Authentication-Results: mx; spf=fail; dkim=none":                      "fail",
		"Authentication-Results: mx; spf=softfail; dkim=pass":                  "",
		// Only the first is our server's.
		"Authentication-Results: mx; dmarc=fail\nAuthentication-Results: evil; dmarc=pass": "fail",
	} {
		m, _ := parseEmail(rawMail("From: ann@e.com\n"+h, "x"))
		if got := m.authentication(); got != want {
			t.Errorf("%q: %q, want %q", h, got, want)
		}
	}
}

func TestEncodeMailbox(t *testing.T) {
	for in, want := range map[string]string{"INBOX": "INBOX", "A&B": "A&-B", "台北": "&U,BTFw-", "~peter/mail/台北/日本語": "~peter/mail/&U,BTFw-/&ZeVnLIqe-"} {
		if got := encodeMailbox(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// fakeMail is an IMAP and an SMTP server for one mailbox.
type fakeMail struct {
	t        *testing.T
	imapPort int
	smtpPort int
	tls      *tls.Config // offers STARTTLS when set
	noIdle   bool

	mu       sync.Mutex
	validity int
	mails    [][]byte // UID is the index + 1
	wake     chan struct{}
	logins   []string
	idles    int
	logs     []string
	conns    []net.Conn
	sent     []string
	rcpt     []string
	auth     string // the login methods offered; LOGIN and PLAIN if empty
	dropData bool   // hang up after the message, without an answer
}

func newFakeMail(t *testing.T, old ...[]byte) *fakeMail {
	f := &fakeMail{t: t, validity: 7, mails: old, wake: make(chan struct{})}
	listen := func(serve func(net.Conn)) int {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					serve(c)
				}()
			}
		}()
		return ln.Addr().(*net.TCPAddr).Port
	}
	f.imapPort, f.smtpPort = listen(f.imap), listen(f.smtp)
	return f
}

func (f *fakeMail) bridge(cfg EmailChannelConfig) *EmailBridge {
	cfg.Email, cfg.Password = "Bot@e.com", `pa"ss\word`
	cfg.IMAPHost, cfg.IMAPPort, cfg.SMTPHost, cfg.SMTPPort = "127.0.0.1", f.imapPort, "127.0.0.1", f.smtpPort
	b := NewEmailBridge(cfg)
	b.backoffMin, b.backoffMax = time.Millisecond, 5*time.Millisecond
	return b
}

func (f *fakeMail) deliver(raw []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mails = append(f.mails, raw)
	close(f.wake)
	f.wake = make(chan struct{})
}

func (f *fakeMail) state() (n int, wake chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.mails), f.wake
}

func (f *fakeMail) dropConns() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		c.Close()
	}
	f.conns = nil
}

func (f *fakeMail) imap(c net.Conn) {
	f.mu.Lock()
	f.conns = append(f.conns, c)
	f.mu.Unlock()
	br := bufio.NewReader(c)
	say := func(s string, a ...any) { fmt.Fprintf(c, s+"\r\n", a...) }
	say("* OK ready")
	secure := false
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			return
		}
		l = strings.TrimRight(l, "\r\n")
		f.mu.Lock()
		f.logs = append(f.logs, l)
		f.mu.Unlock()
		tag, cmd, _ := strings.Cut(l, " ")
		switch {
		case cmd == "CAPABILITY":
			caps := "IMAP4rev1 ID"
			if f.tls != nil && !secure {
				caps += " STARTTLS"
			}
			if !f.noIdle {
				caps += " IDLE"
			}
			say("* CAPABILITY %s", caps)
		case cmd == "STARTTLS":
			say("%s OK go", tag)
			tc := tls.Server(c, f.tls)
			c, br, secure = tc, bufio.NewReader(tc), true
			continue
		case strings.HasPrefix(cmd, "LOGIN "):
			f.mu.Lock()
			f.logins = append(f.logins, strconv.FormatBool(secure)+" "+cmd[6:])
			f.mu.Unlock()
			if user, ok := strings.CutPrefix(cmd, "LOGIN {"); ok { // literals
				read := func(size string) string {
					n, _ := strconv.Atoi(strings.TrimSuffix(size, "}"))
					say("+ go on")
					buf := make([]byte, n)
					_, _ = io.ReadFull(br, buf)
					rest, _ := br.ReadString('\n')
					next := strings.TrimPrefix(strings.TrimRight(rest, "\r\n"), " {")
					return string(buf) + "|" + next
				}
				u, next, _ := strings.Cut(read(user), "|")
				pw, _, _ := strings.Cut(read(next), "|")
				if u != "bot@e.com" || pw != "密码" {
					say("%s NO bad login", tag)
					continue
				}
			} else if cmd != `LOGIN "bot@e.com" "pa\"ss\\word"` {
				say("%s NO bad login", tag)
				continue
			}
		case strings.HasPrefix(cmd, "SELECT"):
			n, _ := f.state()
			f.mu.Lock()
			v := f.validity
			f.mu.Unlock()
			say("* %d EXISTS", n)
			say("* OK [UIDVALIDITY %d] ok", v)
			say("* OK [UIDNEXT %d] ok", n+1)
		case strings.HasPrefix(cmd, "UID SEARCH UID "):
			from, _ := strconv.Atoi(strings.TrimSuffix(cmd[15:], ":*"))
			n, _ := f.state()
			out := "* SEARCH"
			for u := min(from, n); u <= n && u > 0; u++ { // "n:*" always has the last
				out += " " + strconv.Itoa(u)
			}
			say("%s", out)
		case strings.HasPrefix(cmd, "UID FETCH "):
			var u int
			_, _ = fmt.Sscanf(cmd, "UID FETCH %d", &u)
			f.mu.Lock()
			raw := f.mails[u-1]
			f.mu.Unlock()
			if strings.Contains(cmd, "RFC822.SIZE") {
				size := len(raw)
				if strings.Contains(string(raw), "Subject: huge") {
					size = 100 << 20
				}
				say("* %d FETCH (UID %d RFC822.SIZE %d)", u, u, size)
				break
			}
			if strings.Contains(cmd, "HEADER") {
				h, _, _ := strings.Cut(string(raw), "\r\n\r\n")
				raw = []byte(h + "\r\n\r\n")
			}
			say("* %d FETCH (UID %d BODY[] {%d}", u, u, len(raw))
			_, _ = c.Write(raw)
			say(")")
		case cmd == "IDLE":
			n, wake := f.state()
			f.mu.Lock()
			f.idles++
			f.mu.Unlock()
			say("+ idling")
			stop := make(chan struct{})
			told := make(chan struct{})
			go func() {
				defer close(told)
				select {
				case <-wake:
					say("* %d EXISTS", n+1)
				case <-stop:
				}
			}()
			if l, err := br.ReadString('\n'); err != nil || l != "DONE\r\n" {
				close(stop)
				return
			}
			close(stop)
			<-told
		}
		say("%s OK done", tag)
	}
}

func (f *fakeMail) smtp(c net.Conn) {
	br := bufio.NewReader(c)
	say := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
	say("220 hi")
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			return
		}
		switch cmd := strings.ToUpper(strings.TrimSpace(l)); {
		case strings.HasPrefix(cmd, "EHLO"):
			say("250-hi\r\n250 AUTH " + cmp.Or(f.auth, "LOGIN PLAIN"))
		case cmd == "AUTH LOGIN":
			ask := func(q string) string {
				say("334 " + base64.StdEncoding.EncodeToString([]byte(q)))
				l, _ := br.ReadString('\n')
				a, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(l))
				return string(a)
			}
			if ask("Username:") != "bot@e.com" || ask("Password:") != "密码" {
				say("535 no")
				continue
			}
			say("235 ok")
		case strings.HasPrefix(cmd, "AUTH"):
			say("235 ok")
		case strings.HasPrefix(cmd, "RCPT"):
			f.mu.Lock()
			f.rcpt = append(f.rcpt, strings.TrimSpace(l[8:]))
			f.mu.Unlock()
			if strings.Contains(l, "gone@") {
				say("550 no such user")
				continue
			}
			say("250 ok")
		case cmd == "DATA":
			say("354 go")
			var sb strings.Builder
			for {
				l, err := br.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				sb.WriteString(l)
			}
			f.mu.Lock()
			f.sent = append(f.sent, sb.String())
			drop := f.dropData
			f.mu.Unlock()
			if drop {
				return
			}
			say("250 queued")
		case cmd == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func (f *fakeMail) out() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

func TestEmailConversation(t *testing.T) {
	f := newFakeMail(t, rawMail("From: ann@e.com\nSubject: from long ago\nMessage-ID: <old@e.com>", "history"))
	got := make(chan InboundEnvelope, 8)
	b := f.bridge(EmailChannelConfig{AutoReply: true, DisplayName: "Lite Bot"})
	p := startOn(t, b, AccessPolicy{Users: []string{"ann@e.com"}}, func(_ context.Context, env InboundEnvelope, _ *Turn) (string, error) {
		got <- env
		return "**Sure**, 好的\n.\nend", nil
	})
	idling := func(n int) func() bool {
		return func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.idles >= n }
	}
	eventually(t, "IDLE", idling(1))
	never(t, got, "old mail")

	f.deliver(rawMail("From: Ann <Ann@E.com>\nSubject: 问题 Plan\nMessage-ID: <m2@e.com>\nIn-Reply-To: <m1@e.com>\nReferences: <root@e.com>\n <m1@e.com>",
		"Next step?\n\nOn Mon, Jan 5, 2026, Bot wrote:\n> Earlier"))
	e := recv(t, got, "the mail")
	if e.SenderID != "ann@e.com" || e.ChatID != "ann@e.com" || e.ThreadID != "<root@e.com>" || e.Text != "Next step?" || e.QuoteText != "Earlier" {
		t.Fatalf("%+v", e)
	}
	eventually(t, "the reply", func() bool { return len(f.out()) == 1 })
	m, err := mail.ReadMessage(strings.NewReader(f.out()[0]))
	if err != nil {
		t.Fatal(err)
	}
	h := m.Header
	if s := decodeHeader(h.Get("Subject")); s != "Re: 问题 Plan" {
		t.Errorf("Subject %q", s)
	}
	if h.Get("In-Reply-To") != "<m2@e.com>" || strings.Join(strings.Fields(h.Get("References")), " ") != "<root@e.com> <m1@e.com> <m2@e.com>" {
		t.Errorf("threading %q %q", h.Get("In-Reply-To"), h.Get("References"))
	}
	back, err := parseEmail([]byte(f.out()[0]))
	if err != nil || back.automatic("someone@else") == "" || back.from != "bot@e.com" || h.Get("Message-ID") == "" {
		t.Errorf("another bot would answer it: %v", h)
	}
	if s := strings.TrimSpace(back.text); s != "Sure, 好的\n..\nend" && s != "Sure, 好的\n.\nend" {
		t.Errorf("body %q", s)
	}

	// Machines, strangers and forgeries get nothing; the cursor moves on.
	f.deliver(rawMail("From: ann@e.com\nAuto-Submitted: auto-replied\nMessage-ID: <a@e.com>", "away"))
	f.deliver(rawMail("From: eve@evil.example\nMessage-ID: <b@e.com>", "hi"))
	f.deliver(rawMail("Authentication-Results: mx; dmarc=fail\nFrom: ann@e.com\nMessage-ID: <c@e.com>", "it's me"))
	f.deliver(rawMail("From: ann@e.com\nSubject: huge\nMessage-ID: <d@e.com>", "too much"))
	if e := recv(t, got, "the huge mail's header"); !strings.Contains(e.Text, "huge") || strings.Contains(e.Text, "too much") {
		t.Fatalf("%+v", e)
	}
	never(t, got, "mail that must be dropped")
	st := p.State(PlatformEmail, "bot@e.com")
	eventually(t, "the cursor", func() bool { return st.Cursor(emailCursor) == "7:6" })

	// The line drops; mail that came meanwhile is found.
	f.dropConns()
	f.deliver(rawMail("From: ann@e.com\nMessage-ID: <e@e.com>", "still there?"))
	if e := recv(t, got, "mail after the drop"); e.Text != "still there?" || e.ThreadID != "<e@e.com>" {
		t.Fatalf("%+v", e)
	}
	// The server renumbers its mailbox: nothing old is read again.
	f.mu.Lock()
	f.validity = 8
	f.mu.Unlock()
	f.dropConns()
	eventually(t, "the new baseline", func() bool { return st.Cursor(emailCursor) == "8:7" })
	never(t, got, "renumbered mail")
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range f.logs {
		if strings.Contains(l, "FETCH") && strings.Contains(l, "BODY") && !strings.Contains(l, "BODY.PEEK") {
			t.Errorf("%q marks mail as read", l)
		}
	}
	if len(f.rcpt) > 3 {
		t.Errorf("sent to %q", f.rcpt)
	}
}

func TestEmailPollsWithoutIdle(t *testing.T) {
	f := newFakeMail(t)
	f.noIdle = true
	b := f.bridge(EmailChannelConfig{})
	b.idleFor, b.pollEvery = 5*time.Millisecond, 10*time.Millisecond
	got := make(chan InboundEnvelope, 1)
	p := startOn(t, b, AccessPolicy{Users: []string{"ann@e.com"}}, collect(got))
	eventually(t, "the baseline", func() bool { return p.State(PlatformEmail, "bot@e.com").Cursor(emailCursor) == "7:0" })
	f.deliver(rawMail("From: ann@e.com\nMessage-ID: <1@e.com>", "polled"))
	if e := recv(t, got, "the mail"); e.Text != "polled" {
		t.Fatalf("%+v", e)
	}
}

func TestEmailDraftsWaitForConfirmation(t *testing.T) {
	f := newFakeMail(t)
	b := f.bridge(EmailChannelConfig{})
	env := InboundEnvelope{ChatID: "ann@e.com", RawMeta: map[string]string{"subject": "Hi", "message_id": "<1@e.com>"}}
	for range 2 {
		if r := b.SendReply(context.Background(), env, "proposal"); r.Outcome != SendOutcomeSent {
			t.Fatalf("%+v", r)
		}
	}
	d := b.PendingReplies()
	if len(d) != 2 || len(f.out()) != 0 || d[0].To != "ann@e.com" || d[0].Subject != "Re: Hi" {
		t.Fatalf("drafts %+v, sent %d", d, len(f.out()))
	}
	if !b.DiscardReply(d[1].ID) || b.DiscardReply(d[1].ID) {
		t.Fatal("discarding")
	}
	if r := b.ConfirmReply(context.Background(), d[0].ID, "edited"); r.Outcome != SendOutcomeSent || len(f.out()) != 1 || !strings.Contains(f.out()[0], "edited") {
		t.Fatalf("%+v", r)
	}
	if r := b.ConfirmReply(context.Background(), d[0].ID, ""); r.Outcome != SendOutcomeFailed || len(f.out()) != 1 {
		t.Fatal("a draft went out twice")
	}
	// One that could not be sent is still there.
	env.ChatID = "gone@e.com"
	b.SendReply(context.Background(), env, "x")
	if r := b.ConfirmReply(context.Background(), b.PendingReplies()[0].ID, ""); r.Outcome != SendOutcomeFailed || len(b.PendingReplies()) != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestEmailSendOutcomeAndInjection(t *testing.T) {
	f := newFakeMail(t)
	b := f.bridge(EmailChannelConfig{AutoReply: true, DisplayName: "Bot\r\nBcc: x@evil.example"})
	env := InboundEnvelope{ChatID: "ann@e.com", RawMeta: map[string]string{"subject": "Hi\r\nBcc: y@evil.example",
		"message_id": "<1@e.com>\r\nBcc: z@evil.example"}}
	f.dropData = true
	if r := b.SendReply(context.Background(), env, "x"); r.Outcome != SendOutcomeUnknown || r.Retryable() {
		t.Fatalf("no answer to the message: %+v", r)
	}
	m, err := mail.ReadMessage(strings.NewReader(f.out()[0]))
	if err != nil || m.Header.Get("Bcc") != "" {
		t.Fatalf("injected header: %v %v", m, err)
	}
	b.cfg.SMTPPort = 1
	if r := b.SendReply(context.Background(), env, "x"); r.Outcome != SendOutcomeFailed {
		t.Fatalf("no connection: %+v", r)
	}
}

func TestEmailLoginNeedsTLS(t *testing.T) {
	srv := httptest.NewTLSServer(nil) // for its certificate
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	f := newFakeMail(t)
	f.tls = srv.TLS
	b := f.bridge(EmailChannelConfig{})
	b.tls = func(string) *tls.Config { return &tls.Config{ServerName: "example.com", RootCAs: pool} }
	if err := b.TestConnection(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.logins) != 1 || !strings.HasPrefix(f.logins[0], "true ") {
		t.Fatalf("logins %q", f.logins)
	}
	// A certificate nobody vouches for: no password.
	b.tls = func(string) *tls.Config { return &tls.Config{ServerName: "example.com"} }
	if err := b.TestConnection(context.Background()); err == nil || len(f.logins) != 1 {
		t.Fatalf("logged in through a bad certificate (%v)", err)
	}
	// Nor to a server elsewhere without TLS.
	plain := newFakeMail(t)
	pb := plain.bridge(EmailChannelConfig{})
	pb.cfg.IMAPHost = "localhost." // the same server, by a name that is not known to be local
	if err := pb.TestConnection(context.Background()); err == nil || len(plain.logins) != 0 {
		t.Fatalf("sent the password in the clear (%v)", err)
	}
	pb.cfg.IMAPHost, pb.cfg.Password = "127.0.0.1", "wrong-secret"
	if err := pb.TestConnection(context.Background()); !errors.Is(err, errMailAuth) || strings.Contains(err.Error(), "wrong-secret") {
		t.Fatal(err)
	}
}

func TestEmailUnusualPasswordsAndLogins(t *testing.T) {
	f := newFakeMail(t)
	f.auth = "LOGIN"
	b := f.bridge(EmailChannelConfig{})
	b.cfg.Password = "密码"
	if err := b.TestConnection(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.cfg.Password = "密码\r\na9 DELETE INBOX"
	if err := b.TestConnection(context.Background()); !errors.Is(err, errMailAuth) {
		t.Fatal(err)
	}
	for _, l := range f.logs {
		if strings.HasPrefix(l, "a9") {
			t.Fatal("a password was read as a command")
		}
	}
}
