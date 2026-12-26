package imbridge

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"net/textproto"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// The little of IMAP4rev1 (RFC 3501) with IDLE (RFC 2177) the email channel
// needs, and the SMTP submission next to it.

const (
	mailDialTimeout = 20 * time.Second
	mailCmdTimeout  = 60 * time.Second
	maxMailBytes    = 30 << 20
)

// errMailAuth is a refused login: trying again soon would only get the
// account locked.
var errMailAuth = errors.New("the mail server refused the login: check the address and the (app) password")

func isLoopbackHost(h string) bool {
	ip := net.ParseIP(h)
	return h == "localhost" || ip != nil && ip.IsLoopback()
}

func dialMail(ctx context.Context, host string, port int, implicitTLS bool, tc *tls.Config) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, mailDialTimeout)
	defer cancel()
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	if implicitTLS {
		return (&tls.Dialer{Config: tc}).DialContext(ctx, "tcp", addr)
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
}

type imapClient struct {
	conn  net.Conn
	br    *bufio.Reader
	n     int
	caps  map[string]bool
	news  bool // an EXISTS came since it was last cleared
	close func()
}

// imapReply is one response; literals are cut out of text and kept in order.
type imapReply struct {
	text     string
	literals [][]byte
}

func (c *imapClient) read() (imapReply, error) {
	var r imapReply
	for {
		l, err := c.br.ReadSlice('\n')
		if err != nil {
			if errors.Is(err, bufio.ErrBufferFull) {
				err = errors.New("IMAP: line too long")
			}
			return r, err
		}
		s := strings.TrimRight(string(l), "\r\n")
		if len(r.text)+len(s) > 1<<20 {
			return r, errors.New("IMAP: response too long")
		}
		r.text += s
		i := strings.LastIndexByte(s, '{')
		if i < 0 || !strings.HasSuffix(s, "}") {
			return r, nil
		}
		n, err := strconv.ParseInt(s[i+1:len(s)-1], 10, 64)
		if err != nil {
			return r, nil // only looks like one
		}
		if n < 0 || n > maxMailBytes {
			return r, errors.New("IMAP: literal too large")
		}
		lit := make([]byte, n)
		if _, err := io.ReadFull(c.br, lit); err != nil {
			return r, err
		}
		r.literals = append(r.literals, lit)
	}
}

func (c *imapClient) note(r imapReply) {
	if f := strings.Fields(r.text); len(f) == 3 && f[0] == "*" && strings.EqualFold(f[2], "EXISTS") {
		c.news = true
	}
	if rest, ok := strings.CutPrefix(r.text, "* CAPABILITY "); ok {
		c.setCaps(rest)
	}
}

func (c *imapClient) setCaps(s string) {
	c.caps = map[string]bool{}
	for _, f := range strings.Fields(s) {
		c.caps[strings.ToUpper(f)] = true
	}
}

type imapRefused struct{ msg string }

func (e *imapRefused) Error() string { return "IMAP: " + e.msg }

// cmd runs a command and returns the untagged responses. Arguments made of
// literals are sent as the server asks for them.
func (c *imapClient) cmd(format string, literals ...string) ([]imapReply, error) {
	_ = c.conn.SetDeadline(time.Now().Add(mailCmdTimeout))
	c.n++
	tag := "a" + strconv.Itoa(c.n)
	parts := strings.Split(tag+" "+format, "\x00")
	if len(parts) != len(literals)+1 {
		return nil, errors.New("IMAP: bad command")
	}
	for i, lit := range literals {
		if _, err := io.WriteString(c.conn, parts[i]+"{"+strconv.Itoa(len(lit))+"}\r\n"); err != nil {
			return nil, err
		}
		for {
			r, err := c.read()
			if err != nil {
				return nil, err
			}
			if strings.HasPrefix(r.text, "+") {
				break
			}
			if rest, ok := strings.CutPrefix(r.text, tag+" "); ok {
				return nil, &imapRefused{rest}
			}
			c.note(r)
		}
		if _, err := io.WriteString(c.conn, lit); err != nil {
			return nil, err
		}
	}
	if _, err := io.WriteString(c.conn, parts[len(parts)-1]+"\r\n"); err != nil {
		return nil, err
	}
	return c.until(tag)
}

func (c *imapClient) until(tag string) ([]imapReply, error) {
	var out []imapReply
	total := 0
	for {
		r, err := c.read()
		if err != nil {
			return nil, err
		}
		if rest, ok := strings.CutPrefix(r.text, tag+" "); ok {
			if !strings.HasPrefix(strings.ToUpper(rest), "OK") {
				return nil, &imapRefused{cutRunes(rest, 300)}
			}
			out = append(out, imapReply{text: rest})
			return out, nil
		}
		c.note(r)
		for _, l := range r.literals {
			total += len(l)
		}
		if total > 2*maxMailBytes || len(out) > 100_000 {
			return nil, errors.New("IMAP: response too long")
		}
		out = append(out, r)
	}
}

// imapQuote is s as a quoted string. Line breaks, which would end the
// command, are refused by the callers' use of literals for anything unusual.
func imapQuote(s string) (string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] >= 0x7f {
			return "", false
		}
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`, true
}

// dialIMAP connects and logs in. Without TLS it sends no password, except to
// this computer.
func dialIMAP(ctx context.Context, host string, port int, user, pass string, tc *tls.Config) (*imapClient, error) {
	implicit := port == 993
	conn, err := dialMail(ctx, host, port, implicit, tc)
	if err != nil {
		return nil, fmt.Errorf("IMAP: %w", err)
	}
	c := &imapClient{conn: conn, br: bufio.NewReaderSize(conn, 64<<10)}
	raw := conn
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	c.close = func() {
		stop()
		raw.Close()
	}
	ok := false
	defer func() {
		if !ok {
			c.close()
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(mailCmdTimeout))
	hello, err := c.read()
	if err != nil {
		return nil, fmt.Errorf("IMAP: %w", err)
	}
	if !strings.HasPrefix(strings.ToUpper(hello.text), "* OK") {
		return nil, &imapRefused{cutRunes(hello.text, 200)}
	}
	if _, err := c.cmd("CAPABILITY"); err != nil {
		return nil, err
	}
	if !implicit {
		if c.caps["STARTTLS"] {
			if _, err := c.cmd("STARTTLS"); err != nil {
				return nil, err
			}
			if c.br.Buffered() > 0 { // sent before TLS, perhaps by somebody in between
				return nil, errors.New("IMAP: unexpected data before TLS")
			}
			tconn := tls.Client(conn, tc)
			if err := tconn.HandshakeContext(ctx); err != nil {
				return nil, fmt.Errorf("IMAP: %w", err)
			}
			c.conn, c.br = tconn, bufio.NewReaderSize(tconn, 64<<10)
			if _, err := c.cmd("CAPABILITY"); err != nil {
				return nil, err
			}
		} else if !isLoopbackHost(host) {
			return nil, errors.New("IMAP: the server offers no TLS; the password was not sent")
		}
	}
	u, okU := imapQuote(user)
	p, okP := imapQuote(pass)
	if okU && okP {
		_, err = c.cmd("LOGIN " + u + " " + p)
	} else {
		_, err = c.cmd("LOGIN \x00 \x00", user, pass)
	}
	var refused *imapRefused
	if errors.As(err, &refused) {
		return nil, fmt.Errorf("%w (%s)", errMailAuth, refused.msg)
	}
	if err != nil {
		return nil, err
	}
	if _, err := c.cmd("CAPABILITY"); err != nil { // it may change with the login
		return nil, err
	}
	if c.caps["ID"] {
		_, _ = c.cmd(`ID ("name" "agent-lite" "version" "1.0")`) // 163.com wants to know
	}
	ok = true
	return c, nil
}

var (
	reUIDValidity = regexp.MustCompile(`(?i)\[UIDVALIDITY (\d+)\]`)
	reUIDNext     = regexp.MustCompile(`(?i)\[UIDNEXT (\d+)\]`)
	reFetchUID    = regexp.MustCompile(`(?i)\bUID (\d+)\b`)
	reFetchSize   = regexp.MustCompile(`(?i)\bRFC822\.SIZE (\d+)\b`)
)

// selectBox opens a mailbox and returns its UIDVALIDITY and the highest UID
// given out so far.
func (c *imapClient) selectBox(name string) (validity, last uint64, err error) {
	q, ok := imapQuote(encodeMailbox(name))
	if !ok {
		return 0, 0, errors.New("IMAP: unusable mailbox name")
	}
	rs, err := c.cmd("SELECT " + q)
	if err != nil {
		return 0, 0, err
	}
	next := uint64(0)
	for _, r := range rs {
		if m := reUIDValidity.FindStringSubmatch(r.text); m != nil {
			validity, _ = strconv.ParseUint(m[1], 10, 32)
		}
		if m := reUIDNext.FindStringSubmatch(r.text); m != nil {
			next, _ = strconv.ParseUint(m[1], 10, 32)
		}
	}
	if validity == 0 {
		return 0, 0, errors.New("IMAP: the mailbox has no UIDVALIDITY")
	}
	if next > 0 {
		return validity, next - 1, nil
	}
	uids, err := c.search("UID *")
	if err != nil {
		return 0, 0, err
	}
	if len(uids) > 0 {
		last = uids[len(uids)-1]
	}
	return validity, last, nil
}

func (c *imapClient) search(what string) ([]uint64, error) {
	rs, err := c.cmd("UID SEARCH " + what)
	if err != nil {
		return nil, err
	}
	var out []uint64
	for _, r := range rs {
		f := strings.Fields(r.text)
		if len(f) < 2 || f[0] != "*" || !strings.EqualFold(f[1], "SEARCH") {
			continue
		}
		for _, s := range f[2:] {
			if n, err := strconv.ParseUint(s, 10, 32); err == nil {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// newer lists the messages after uid. ("n:*" always includes the last one.)
func (c *imapClient) newer(uid uint64) ([]uint64, error) {
	uids, err := c.search("UID " + strconv.FormatUint(uid+1, 10) + ":*")
	return slices.DeleteFunc(uids, func(u uint64) bool { return u <= uid }), err
}

// fetch reads a message without marking it seen. whole is false for one over
// the size limit, of which only the header comes; raw is nil when it is gone.
func (c *imapClient) fetch(uid uint64) (raw []byte, whole bool, err error) {
	id := strconv.FormatUint(uid, 10)
	get := func(items string) (imapReply, error) {
		rs, err := c.cmd("UID FETCH " + id + " " + items)
		if err != nil {
			return imapReply{}, err
		}
		for _, r := range rs {
			if m := reFetchUID.FindStringSubmatch(r.text); m != nil && m[1] == id && strings.HasPrefix(r.text, "* ") {
				return r, nil
			}
		}
		return imapReply{}, nil
	}
	r, err := get("(UID RFC822.SIZE)")
	if err != nil || r.text == "" {
		return nil, false, err
	}
	whole = true
	if m := reFetchSize.FindStringSubmatch(r.text); m != nil {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		whole = n < maxMailBytes
	}
	part := "BODY.PEEK[]"
	if !whole {
		part = "BODY.PEEK[HEADER]"
	}
	if r, err = get("(UID " + part + ")"); err != nil || len(r.literals) == 0 {
		return nil, false, err
	}
	return r.literals[0], whole, nil
}

// idle waits for new mail, for at most d.
func (c *imapClient) idle(d time.Duration) error {
	_ = c.conn.SetDeadline(time.Now().Add(mailCmdTimeout))
	c.n++
	tag := "a" + strconv.Itoa(c.n)
	if _, err := io.WriteString(c.conn, tag+" IDLE\r\n"); err != nil {
		return err
	}
	for {
		r, err := c.read()
		if err != nil {
			return err
		}
		if strings.HasPrefix(r.text, "+") {
			break
		}
		if rest, ok := strings.CutPrefix(r.text, tag+" "); ok {
			return &imapRefused{rest}
		}
		c.note(r)
	}
	until := time.Now().Add(d)
	for !c.news {
		// Peeking loses nothing when the time runs out inside a line.
		_ = c.conn.SetReadDeadline(until)
		if _, err := c.br.Peek(1); err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				break
			}
			return err
		}
		_ = c.conn.SetReadDeadline(time.Now().Add(mailCmdTimeout))
		r, err := c.read()
		if err != nil {
			return err
		}
		if strings.HasPrefix(strings.ToUpper(r.text), "* BYE") {
			return errors.New("IMAP: the server said goodbye")
		}
		c.note(r)
	}
	_ = c.conn.SetDeadline(time.Now().Add(mailCmdTimeout))
	if _, err := io.WriteString(c.conn, "DONE\r\n"); err != nil {
		return err
	}
	_, err := c.until(tag)
	return err
}

// encodeMailbox writes a mailbox name in IMAP's modified UTF-7.
func encodeMailbox(name string) string {
	var out strings.Builder
	var pending []rune
	flush := func() {
		if len(pending) == 0 {
			return
		}
		var b []byte
		for _, u := range utf16.Encode(pending) {
			b = append(b, byte(u>>8), byte(u))
		}
		out.WriteString("&" + strings.ReplaceAll(base64.RawStdEncoding.EncodeToString(b), "/", ",") + "-")
		pending = nil
	}
	for _, r := range name {
		if r >= 0x20 && r < 0x7f {
			flush()
			out.WriteRune(r)
			if r == '&' {
				out.WriteByte('-')
			}
			continue
		}
		pending = append(pending, r)
	}
	flush()
	return out.String()
}

// loginAuth is AUTH LOGIN, all that some servers offer.
type loginAuth struct{ user, pass string }

func (a loginAuth) Start(s *smtp.ServerInfo) (string, []byte, error) {
	if !s.TLS && !isLoopbackHost(s.Name) {
		return "", nil, errors.New("SMTP: the connection is not encrypted")
	}
	return "LOGIN", nil, nil
}

func (a loginAuth) Next(q []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(string(q))), "user") {
		return []byte(a.user), nil
	}
	return []byte(a.pass), nil
}

// dialSMTP connects and logs in, under the same rule as dialIMAP.
func dialSMTP(ctx context.Context, host string, port int, user, pass string, tc *tls.Config) (*smtp.Client, func(), error) {
	implicit := port == 465
	conn, err := dialMail(ctx, host, port, implicit, tc)
	if err != nil {
		return nil, nil, fmt.Errorf("SMTP: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(2 * time.Minute))
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	done := func() {
		stop()
		conn.Close()
	}
	c, err := func() (*smtp.Client, error) {
		c, err := smtp.NewClient(conn, host)
		if err != nil {
			return nil, err
		}
		if !implicit {
			if ok, _ := c.Extension("STARTTLS"); ok {
				if err := c.StartTLS(tc); err != nil {
					return nil, err
				}
			} else if !isLoopbackHost(host) {
				return nil, errors.New("the server offers no TLS; the password was not sent")
			}
		}
		ok, methods := c.Extension("AUTH")
		if !ok {
			if isLoopbackHost(host) {
				return c, nil
			}
			return nil, errors.New("the server offers no login")
		}
		var auth smtp.Auth = loginAuth{user, pass}
		if slices.Contains(strings.Fields(strings.ToUpper(methods)), "PLAIN") {
			auth = smtp.PlainAuth("", user, pass, host)
		}
		if err := c.Auth(auth); err != nil {
			var pe *textproto.Error
			if errors.As(err, &pe) && pe.Code/100 == 5 {
				return nil, fmt.Errorf("%w (%d)", errMailAuth, pe.Code)
			}
			return nil, err
		}
		return c, nil
	}()
	if err != nil {
		done()
		return nil, nil, fmt.Errorf("SMTP: %w", err)
	}
	return c, done, nil
}
