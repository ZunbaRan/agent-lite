package sysmgr

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// EmailConnectorConfig configures the pure-Go IMAP + SMTP email connector.
type EmailConnectorConfig struct {
	Enabled     bool   `json:"enabled"`
	Preset      string `json:"preset,omitempty"` // "gmail" | "outlook" | "qq" | "163" | "feishu" | "custom"
	Email       string `json:"email,omitempty"`
	Password    string `json:"password,omitempty"`
	IMAPHost    string `json:"imap_host,omitempty"`
	IMAPPort    int    `json:"imap_port,omitempty"`
	SMTPHost    string `json:"smtp_host,omitempty"`
	SMTPPort    int    `json:"smtp_port,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	ReadOnly    bool   `json:"read_only"`
}

// EmailPreset defines DS-Bot-style auto-filled IMAP/SMTP defaults for major mail providers.
type EmailPreset struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	NameZH   string   `json:"name_zh"`
	Domains  []string `json:"domains,omitempty"`
	IMAPHost string   `json:"imap_host"`
	IMAPPort int      `json:"imap_port"`
	SMTPHost string   `json:"smtp_host"`
	SMTPPort int      `json:"smtp_port"`
}

var emailPresets = []EmailPreset{
	{
		ID:       "gmail",
		Name:     "Gmail",
		NameZH:   "Gmail",
		Domains:  []string{"gmail.com", "googlemail.com"},
		IMAPHost: "imap.gmail.com",
		IMAPPort: 993,
		SMTPHost: "smtp.gmail.com",
		SMTPPort: 465,
	},
	{
		ID:       "outlook",
		Name:     "Outlook",
		NameZH:   "Outlook",
		Domains:  []string{"outlook.com", "hotmail.com", "live.com", "office365.com"},
		IMAPHost: "outlook.office365.com",
		IMAPPort: 993,
		SMTPHost: "smtp.office365.com",
		SMTPPort: 587,
	},
	{
		ID:       "qq",
		Name:     "QQ Mail",
		NameZH:   "QQ 邮箱",
		Domains:  []string{"qq.com", "foxmail.com"},
		IMAPHost: "imap.qq.com",
		IMAPPort: 993,
		SMTPHost: "smtp.qq.com",
		SMTPPort: 465,
	},
	{
		ID:       "163",
		Name:     "163 Mail",
		NameZH:   "163 邮箱",
		Domains:  []string{"163.com", "126.com", "yeah.net"},
		IMAPHost: "imap.163.com",
		IMAPPort: 993,
		SMTPHost: "smtp.163.com",
		SMTPPort: 465,
	},
	{
		ID:       "feishu",
		Name:     "Feishu Mail",
		NameZH:   "飞书邮箱",
		Domains:  []string{"feishu.cn", "larksuite.com"},
		IMAPHost: "imap.feishu.cn",
		IMAPPort: 993,
		SMTPHost: "smtp.feishu.cn",
		SMTPPort: 465,
	},
	{
		ID:       "custom",
		Name:     "Custom",
		NameZH:   "自定义",
		IMAPHost: "",
		IMAPPort: 993,
		SMTPHost: "",
		SMTPPort: 465,
	},
}

// EmailPresets returns the ordered list of supported mail provider presets.
func EmailPresets() []EmailPreset {
	out := make([]EmailPreset, len(emailPresets))
	copy(out, emailPresets)
	return out
}

// EmailPresetByID finds a preset by ID (defaults to custom if unknown).
func EmailPresetByID(id string) (EmailPreset, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, p := range emailPresets {
		if p.ID == id {
			return p, true
		}
	}
	return EmailPreset{}, false
}

// DetectEmailPreset guesses a provider preset from an email address domain.
func DetectEmailPreset(email string) (EmailPreset, bool) {
	parts := strings.Split(strings.TrimSpace(strings.ToLower(email)), "@")
	if len(parts) != 2 || parts[1] == "" {
		return EmailPreset{}, false
	}
	domain := parts[1]
	for _, p := range emailPresets {
		for _, d := range p.Domains {
			if d == domain {
				return p, true
			}
		}
	}
	return EmailPreset{}, false
}

// ApplyEmailPreset applies preset defaults to cfg (updating Preset, IMAP/SMTP host & port).
func ApplyEmailPreset(cfg *EmailConnectorConfig, presetID string) {
	if cfg == nil {
		return
	}
	p, ok := EmailPresetByID(presetID)
	if !ok {
		p, _ = EmailPresetByID("custom")
	}
	cfg.Preset = p.ID
	if p.ID != "custom" {
		cfg.IMAPHost = p.IMAPHost
		cfg.IMAPPort = p.IMAPPort
		cfg.SMTPHost = p.SMTPHost
		cfg.SMTPPort = p.SMTPPort
	} else {
		if cfg.IMAPPort <= 0 {
			cfg.IMAPPort = 993
		}
		if cfg.SMTPPort <= 0 {
			cfg.SMTPPort = 465
		}
	}
}

// ResolveEmailConfig normalizes an EmailConnectorConfig, filling missing host/port
// values from the chosen or domain-detected preset without overwriting explicit overrides.
func ResolveEmailConfig(cfg EmailConnectorConfig) EmailConnectorConfig {
	cfg.Preset = strings.ToLower(strings.TrimSpace(cfg.Preset))
	cfg.Email = strings.TrimSpace(cfg.Email)
	cfg.Password = strings.TrimSpace(cfg.Password)
	cfg.IMAPHost = strings.TrimSpace(cfg.IMAPHost)
	cfg.SMTPHost = strings.TrimSpace(cfg.SMTPHost)
	cfg.DisplayName = strings.TrimSpace(cfg.DisplayName)

	var preset EmailPreset
	var ok bool
	if cfg.Preset != "" {
		preset, ok = EmailPresetByID(cfg.Preset)
	}
	if !ok && cfg.Email != "" {
		preset, ok = DetectEmailPreset(cfg.Email)
		if ok {
			cfg.Preset = preset.ID
		}
	}
	if ok && preset.ID != "custom" {
		if cfg.IMAPHost == "" {
			cfg.IMAPHost = preset.IMAPHost
		}
		if cfg.IMAPPort <= 0 {
			cfg.IMAPPort = preset.IMAPPort
		}
		if cfg.SMTPHost == "" {
			cfg.SMTPHost = preset.SMTPHost
		}
		if cfg.SMTPPort <= 0 {
			cfg.SMTPPort = preset.SMTPPort
		}
	}
	if cfg.Preset == "" {
		cfg.Preset = "custom"
	}
	if cfg.IMAPPort <= 0 {
		cfg.IMAPPort = 993
	}
	if cfg.SMTPPort <= 0 {
		cfg.SMTPPort = 465
	}
	return cfg
}

// EmailTestResult summarizes the outcome of a live IMAP + SMTP connection check.
type EmailTestResult struct {
	Email      string `json:"email"`
	Preset     string `json:"preset"`
	IMAPOK     bool   `json:"imap_ok"`
	SMTPOK     bool   `json:"smtp_ok"`
	InboxCount int    `json:"inbox_count"`
	Detail     string `json:"detail"`
}

// EmailSummary is a lightweight header summary returned by ListInbox / SearchMail.
type EmailSummary struct {
	UID       uint32 `json:"uid"`
	Subject   string `json:"subject"`
	From      string `json:"from"`
	To        string `json:"to,omitempty"`
	Date      string `json:"date,omitempty"`
	MessageID string `json:"message_id,omitempty"`
}

// EmailMessage is a full decoded email message returned by ReadMail.
type EmailMessage struct {
	UID       uint32 `json:"uid"`
	Subject   string `json:"subject"`
	From      string `json:"from"`
	To        string `json:"to,omitempty"`
	Date      string `json:"date,omitempty"`
	MessageID string `json:"message_id,omitempty"`
	Body      string `json:"body"`
	RawSize   int    `json:"raw_size"`
}

// EmailClient is a pure-Go (CGO_ENABLED=0) IMAP + SMTP email client built purely
// on Go's standard library (crypto/tls, net/smtp, net/mail, mime).
type EmailClient struct {
	cfg       EmailConnectorConfig
	tlsConfig *tls.Config
	timeout   time.Duration
}

// NewEmailClient constructs an EmailClient with preset defaults resolved.
func NewEmailClient(cfg EmailConnectorConfig) *EmailClient {
	return &EmailClient{
		cfg:     ResolveEmailConfig(cfg),
		timeout: 15 * time.Second,
	}
}

// SetTLSConfig overrides the TLS configuration (primarily for local TLS test servers).
func (c *EmailClient) SetTLSConfig(tlsCfg *tls.Config) {
	c.tlsConfig = tlsCfg
}

// Config returns the resolved email connector configuration.
func (c *EmailClient) Config() EmailConnectorConfig {
	return c.cfg
}

// TestConnection verifies both IMAP TLS login (plus INBOX selection) and SMTP handshake/auth.
func (c *EmailClient) TestConnection(ctx context.Context) (EmailTestResult, error) {
	if err := c.validateCredentials(true, true); err != nil {
		return EmailTestResult{}, err
	}
	ic, err := c.dialIMAP(ctx)
	if err != nil {
		return EmailTestResult{}, fmt.Errorf("IMAP check failed: %w", err)
	}
	inboxCount, selErr := ic.selectInbox()
	_ = ic.logout()
	if selErr != nil {
		return EmailTestResult{}, fmt.Errorf("IMAP SELECT INBOX failed: %w", selErr)
	}

	if err := c.verifySMTP(ctx); err != nil {
		return EmailTestResult{
			Email:      c.cfg.Email,
			Preset:     c.cfg.Preset,
			IMAPOK:     true,
			SMTPOK:     false,
			InboxCount: inboxCount,
		}, fmt.Errorf("SMTP check failed: %w", err)
	}

	return EmailTestResult{
		Email:      c.cfg.Email,
		Preset:     c.cfg.Preset,
		IMAPOK:     true,
		SMTPOK:     true,
		InboxCount: inboxCount,
		Detail:     fmt.Sprintf("IMAP + SMTP verified for %s (%d messages in INBOX)", c.cfg.Email, inboxCount),
	}, nil
}

// ListInbox fetches the most recent N messages from INBOX (newest first).
func (c *EmailClient) ListInbox(ctx context.Context, limit int) ([]EmailSummary, error) {
	if err := c.validateCredentials(true, false); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	ic, err := c.dialIMAP(ctx)
	if err != nil {
		return nil, err
	}
	defer ic.logout()

	if _, err := ic.selectInbox(); err != nil {
		return nil, err
	}
	uids, err := ic.uidSearch("ALL")
	if err != nil {
		return nil, err
	}
	if len(uids) == 0 {
		return nil, nil
	}
	if len(uids) > limit {
		uids = uids[len(uids)-limit:]
	}
	return ic.fetchHeaders(uids)
}

// SearchMail searches INBOX messages matching query (subject, sender, or body text).
func (c *EmailClient) SearchMail(ctx context.Context, query string, limit int) ([]EmailSummary, error) {
	if err := c.validateCredentials(true, false); err != nil {
		return nil, err
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return c.ListInbox(ctx, limit)
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	ic, err := c.dialIMAP(ctx)
	if err != nil {
		return nil, err
	}
	defer ic.logout()

	if _, err := ic.selectInbox(); err != nil {
		return nil, err
	}
	q := imapQuote(query)
	uids, err := ic.uidSearch("TEXT " + q)
	if err != nil {
		// Fallback for servers that prefer SUBJECT search or reject CHARSET/TEXT.
		uids, err = ic.uidSearch("SUBJECT " + q)
		if err != nil {
			return nil, err
		}
	}
	if len(uids) == 0 {
		return nil, nil
	}
	if len(uids) > limit {
		uids = uids[len(uids)-limit:]
	}
	return ic.fetchHeaders(uids)
}

// ReadMail fetches and decodes a full email message by IMAP UID.
func (c *EmailClient) ReadMail(ctx context.Context, uid uint32) (EmailMessage, error) {
	if err := c.validateCredentials(true, false); err != nil {
		return EmailMessage{}, err
	}
	if uid == 0 {
		return EmailMessage{}, errors.New("email UID must be > 0")
	}
	ic, err := c.dialIMAP(ctx)
	if err != nil {
		return EmailMessage{}, err
	}
	defer ic.logout()

	if _, err := ic.selectInbox(); err != nil {
		return EmailMessage{}, err
	}
	raw, err := ic.fetchFullBody(uid)
	if err != nil {
		return EmailMessage{}, err
	}
	return parseRawEmail(uid, raw), nil
}

// SendMail sends a plain-text UTF-8 email via SMTP (implicit TLS on 465, STARTTLS otherwise).
// Strictly blocked whenever ReadOnly is true.
func (c *EmailClient) SendMail(ctx context.Context, to []string, subject, body string) error {
	if c.cfg.ReadOnly {
		return errors.New("email connector is in read-only mode (send_mail blocked)")
	}
	if err := c.validateCredentials(false, true); err != nil {
		return err
	}
	cleanTo := make([]string, 0, len(to))
	for _, addr := range to {
		addr = strings.TrimSpace(addr)
		if addr != "" {
			cleanTo = append(cleanTo, addr)
		}
	}
	if len(cleanTo) == 0 {
		return errors.New("at least one recipient (to) is required")
	}
	if strings.TrimSpace(subject) == "" && strings.TrimSpace(body) == "" {
		return errors.New("email subject or body is required")
	}

	sc, err := c.dialSMTP(ctx)
	if err != nil {
		return err
	}
	defer sc.Close()

	if err := sc.Mail(c.cfg.Email); err != nil {
		return fmt.Errorf("SMTP MAIL FROM: %w", err)
	}
	for _, rcpt := range cleanTo {
		parsed, err := mail.ParseAddress(rcpt)
		addr := rcpt
		if err == nil && parsed != nil && parsed.Address != "" {
			addr = parsed.Address
		}
		if err := sc.Rcpt(addr); err != nil {
			return fmt.Errorf("SMTP RCPT TO %s: %w", addr, err)
		}
	}
	wc, err := sc.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA: %w", err)
	}
	msgBytes := buildRFC5322Message(c.cfg.Email, c.cfg.DisplayName, cleanTo, subject, body)
	if _, err := wc.Write(msgBytes); err != nil {
		_ = wc.Close()
		return fmt.Errorf("SMTP write body: %w", err)
	}
	if err := wc.Close(); err != nil {
		return fmt.Errorf("SMTP finish DATA: %w", err)
	}
	_ = sc.Quit()
	return nil
}

func (c *EmailClient) validateCredentials(needIMAP, needSMTP bool) error {
	if c.cfg.Email == "" {
		return errors.New("email address is required")
	}
	if c.cfg.Password == "" {
		return errors.New("email password / app password is required")
	}
	if needIMAP && c.cfg.IMAPHost == "" {
		return errors.New("IMAP host is required")
	}
	if needSMTP && c.cfg.SMTPHost == "" {
		return errors.New("SMTP host is required")
	}
	return nil
}

func (c *EmailClient) makeTLSConfig(serverName string) *tls.Config {
	if c.tlsConfig != nil {
		cp := c.tlsConfig.Clone()
		if cp.ServerName == "" {
			cp.ServerName = serverName
		}
		return cp
	}
	return &tls.Config{
		ServerName: serverName,
		MinVersion: tls.VersionTLS12,
	}
}

func (c *EmailClient) dialDeadline(ctx context.Context) (time.Time, *net.Dialer) {
	timeout := c.timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	deadline := time.Now().Add(timeout)
	if ctx != nil {
		if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}
	}
	return deadline, &net.Dialer{Timeout: timeout, Deadline: deadline}
}

// ==================== PURE-GO SMTP CLIENT ====================

func (c *EmailClient) verifySMTP(ctx context.Context) error {
	sc, err := c.dialSMTP(ctx)
	if err != nil {
		return err
	}
	_ = sc.Noop()
	_ = sc.Quit()
	return nil
}

func (c *EmailClient) dialSMTP(ctx context.Context) (*smtp.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	addr := net.JoinHostPort(c.cfg.SMTPHost, strconv.Itoa(c.cfg.SMTPPort))
	deadline, dialer := c.dialDeadline(ctx)
	tlsCfg := c.makeTLSConfig(c.cfg.SMTPHost)

	var conn net.Conn
	var err error
	implicitTLS := c.cfg.SMTPPort == 465
	if implicitTLS {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: tlsCfg}
		conn, err = tlsDialer.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("dial SMTP %s: %w", addr, err)
	}
	_ = conn.SetDeadline(deadline)

	sc, err := smtp.NewClient(conn, c.cfg.SMTPHost)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("SMTP handshake %s: %w", addr, err)
	}

	if !implicitTLS {
		if ok, _ := sc.Extension("STARTTLS"); ok {
			if err := sc.StartTLS(tlsCfg); err != nil {
				_ = sc.Close()
				return nil, fmt.Errorf("SMTP STARTTLS: %w", err)
			}
		}
	}

	if ok, mechanisms := sc.Extension("AUTH"); ok {
		mechUpper := strings.ToUpper(mechanisms)
		var auth smtp.Auth
		if strings.Contains(mechUpper, "PLAIN") {
			auth = smtp.PlainAuth("", c.cfg.Email, c.cfg.Password, c.cfg.SMTPHost)
		} else if strings.Contains(mechUpper, "LOGIN") {
			auth = &smtpLoginAuth{username: c.cfg.Email, password: c.cfg.Password}
		} else {
			auth = smtp.PlainAuth("", c.cfg.Email, c.cfg.Password, c.cfg.SMTPHost)
		}
		if err := sc.Auth(auth); err != nil {
			_ = sc.Close()
			return nil, fmt.Errorf("SMTP auth: %w", err)
		}
	}
	return sc, nil
}

type smtpLoginAuth struct {
	username, password string
}

func (a *smtpLoginAuth) Start(_ *smtp.ServerInfo) (string, []byte, error) {
	return "LOGIN", nil, nil
}

func (a *smtpLoginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	prompt := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.Contains(prompt, "user"):
		return []byte(a.username), nil
	case strings.Contains(prompt, "pass"):
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("unexpected SMTP LOGIN challenge: %q", string(fromServer))
	}
}

func buildRFC5322Message(fromEmail, displayName string, to []string, subject, body string) []byte {
	fromHeader := fromEmail
	if displayName != "" {
		fromHeader = (&mail.Address{Name: displayName, Address: fromEmail}).String()
	}
	encodedSubj := mime.QEncoding.Encode("utf-8", strings.ReplaceAll(strings.ReplaceAll(subject, "\r", ""), "\n", " "))
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "From: %s\r\n", fromHeader)
	fmt.Fprintf(&buf, "To: %s\r\n", strings.Join(to, ", "))
	fmt.Fprintf(&buf, "Subject: %s\r\n", encodedSubj)
	fmt.Fprintf(&buf, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(&buf, "MIME-Version: 1.0\r\n")
	fmt.Fprintf(&buf, "Content-Type: text/plain; charset=UTF-8\r\n")
	fmt.Fprintf(&buf, "Content-Transfer-Encoding: base64\r\n\r\n")
	encodedBody := base64.StdEncoding.EncodeToString([]byte(body))
	for i := 0; i < len(encodedBody); i += 76 {
		end := i + 76
		if end > len(encodedBody) {
			end = len(encodedBody)
		}
		buf.WriteString(encodedBody[i:end])
		buf.WriteString("\r\n")
	}
	return buf.Bytes()
}

// ==================== MINIMAL PURE-GO RFC 3501 IMAP CLIENT ====================

type imapConn struct {
	conn   net.Conn
	r      *bufio.Reader
	w      *bufio.Writer
	tagSeq int
}

type imapResponse struct {
	status   string // "OK" | "NO" | "BAD"
	text     string
	untagged []string
	literals [][]byte
}

var (
	reIMAPLiteral = regexp.MustCompile(`\{(\d+)\}$`)
	reIMAPExists  = regexp.MustCompile(`^\*\s+(\d+)\s+EXISTS\b`)
	reIMAPUID     = regexp.MustCompile(`(?i)\bUID\s+(\d+)\b`)
)

func (c *EmailClient) dialIMAP(ctx context.Context) (*imapConn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	addr := net.JoinHostPort(c.cfg.IMAPHost, strconv.Itoa(c.cfg.IMAPPort))
	deadline, dialer := c.dialDeadline(ctx)
	tlsCfg := c.makeTLSConfig(c.cfg.IMAPHost)

	var conn net.Conn
	var err error
	useSTARTTLS := c.cfg.IMAPPort == 143
	if useSTARTTLS {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	} else {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: tlsCfg}
		conn, err = tlsDialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("dial IMAP %s: %w", addr, err)
	}
	_ = conn.SetDeadline(deadline)

	ic := &imapConn{
		conn: conn,
		r:    bufio.NewReaderSize(conn, 32<<10),
		w:    bufio.NewWriter(conn),
	}

	// Read server greeting (* OK ...)
	greeting, err := ic.readLine()
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("IMAP greeting: %w", err)
	}
	if !strings.HasPrefix(strings.ToUpper(greeting), "* OK") && !strings.HasPrefix(strings.ToUpper(greeting), "* PREAUTH") {
		_ = conn.Close()
		return nil, fmt.Errorf("unexpected IMAP greeting: %s", greeting)
	}

	if useSTARTTLS {
		if _, err := ic.cmd("STARTTLS"); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("IMAP STARTTLS: %w", err)
		}
		tlsConn := tls.Client(conn, tlsCfg)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("IMAP STARTTLS handshake: %w", err)
		}
		ic.conn = tlsConn
		ic.r = bufio.NewReaderSize(tlsConn, 32<<10)
		ic.w = bufio.NewWriter(tlsConn)
	}

	// LOGIN
	if _, err := ic.cmd(fmt.Sprintf("LOGIN %s %s", imapQuote(c.cfg.Email), imapQuote(c.cfg.Password))); err != nil {
		_ = ic.conn.Close()
		return nil, fmt.Errorf("IMAP login: %w", err)
	}

	// RFC 2971 IMAP ID (required by 163/126 Mail to avoid "Unsafe Login"; harmless elsewhere).
	_, _ = ic.cmd(`ID ("name" "agent-lite" "version" "1.0" "vendor" "Agent Lite")`)

	return ic, nil
}

func (ic *imapConn) nextTag() string {
	ic.tagSeq++
	return fmt.Sprintf("A%04d", ic.tagSeq)
}

func (ic *imapConn) readLine() (string, error) {
	line, err := ic.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (ic *imapConn) cmd(command string) (*imapResponse, error) {
	tag := ic.nextTag()
	if _, err := ic.w.WriteString(tag + " " + command + "\r\n"); err != nil {
		return nil, err
	}
	if err := ic.w.Flush(); err != nil {
		return nil, err
	}

	resp := &imapResponse{}
	prefix := tag + " "
	for {
		line, err := ic.readLine()
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(line, prefix) {
			rest := strings.TrimSpace(line[len(prefix):])
			parts := strings.SplitN(rest, " ", 2)
			resp.status = strings.ToUpper(parts[0])
			if len(parts) > 1 {
				resp.text = parts[1]
			}
			if resp.status != "OK" {
				return resp, fmt.Errorf("IMAP %s: %s", resp.status, resp.text)
			}
			return resp, nil
		}

		// Handle RFC 3501 literal blocks ending with {N}
		if m := reIMAPLiteral.FindStringSubmatch(line); len(m) == 2 {
			litLen, convErr := strconv.Atoi(m[1])
			if convErr == nil && litLen >= 0 && litLen <= 16<<20 {
				buf := make([]byte, litLen)
				if _, err := io.ReadFull(ic.r, buf); err != nil {
					return nil, fmt.Errorf("read IMAP literal (%d bytes): %w", litLen, err)
				}
				resp.untagged = append(resp.untagged, line)
				resp.literals = append(resp.literals, buf)
				// Consume trailing closing parenthesis line for this FETCH item if present.
				if tail, err := ic.readLine(); err == nil && tail != "" {
					resp.untagged = append(resp.untagged, tail)
				}
				continue
			}
		}
		resp.untagged = append(resp.untagged, line)
	}
}

func (ic *imapConn) selectInbox() (int, error) {
	resp, err := ic.cmd("SELECT INBOX")
	if err != nil {
		return 0, err
	}
	exists := 0
	for _, line := range resp.untagged {
		if m := reIMAPExists.FindStringSubmatch(strings.ToUpper(line)); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil {
				exists = n
			}
		}
	}
	return exists, nil
}

func (ic *imapConn) uidSearch(criteria string) ([]uint32, error) {
	resp, err := ic.cmd("UID SEARCH " + criteria)
	if err != nil {
		return nil, err
	}
	var uids []uint32
	for _, line := range resp.untagged {
		upper := strings.ToUpper(line)
		if !strings.HasPrefix(upper, "* SEARCH") {
			continue
		}
		fields := strings.Fields(line)
		for i := 2; i < len(fields); i++ {
			if v, err := strconv.ParseUint(fields[i], 10, 32); err == nil && v > 0 {
				uids = append(uids, uint32(v))
			}
		}
	}
	return uids, nil
}

func (ic *imapConn) fetchHeaders(uids []uint32) ([]EmailSummary, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	parts := make([]string, len(uids))
	for i, u := range uids {
		parts[i] = strconv.FormatUint(uint64(u), 10)
	}
	seqSet := strings.Join(parts, ",")
	resp, err := ic.cmd(fmt.Sprintf("UID FETCH %s (UID BODY.PEEK[HEADER.FIELDS (SUBJECT FROM TO DATE MESSAGE-ID)])", seqSet))
	if err != nil {
		return nil, err
	}

	// Pair each literal with its preceding FETCH line containing UID.
	byUID := make(map[uint32]EmailSummary, len(uids))
	litIdx := 0
	for _, line := range resp.untagged {
		if !reIMAPLiteral.MatchString(line) {
			continue
		}
		if litIdx >= len(resp.literals) {
			break
		}
		rawHdr := resp.literals[litIdx]
		litIdx++

		var uid uint32
		if m := reIMAPUID.FindStringSubmatch(line); len(m) == 2 {
			if v, err := strconv.ParseUint(m[1], 10, 32); err == nil {
				uid = uint32(v)
			}
		}
		if uid == 0 && litIdx-1 < len(uids) {
			uid = uids[litIdx-1]
		}
		summary := parseEmailHeaderSummary(uid, rawHdr)
		byUID[uid] = summary
	}

	// Return newest first (reverse UID order).
	out := make([]EmailSummary, 0, len(byUID))
	for i := len(uids) - 1; i >= 0; i-- {
		if s, ok := byUID[uids[i]]; ok {
			out = append(out, s)
		}
	}
	return out, nil
}

func (ic *imapConn) fetchFullBody(uid uint32) ([]byte, error) {
	resp, err := ic.cmd(fmt.Sprintf("UID FETCH %d (UID BODY.PEEK[])", uid))
	if err != nil {
		return nil, err
	}
	if len(resp.literals) == 0 {
		return nil, fmt.Errorf("email UID %d not found", uid)
	}
	return resp.literals[0], nil
}

func (ic *imapConn) logout() error {
	_, _ = ic.cmd("LOGOUT")
	return ic.conn.Close()
}

func imapQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return `"` + s + `"`
}

// ==================== MIME HEADER & BODY PARSING ====================

func decodeMIMEHeader(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	dec := mime.WordDecoder{
		CharsetReader: func(charset string, input io.Reader) (io.Reader, error) {
			// Pass bytes through for unknown non-UTF8 charsets instead of failing completely.
			return input, nil
		},
	}
	if s, err := dec.DecodeHeader(raw); err == nil {
		return strings.TrimSpace(s)
	}
	return raw
}

func parseEmailHeaderSummary(uid uint32, rawHeader []byte) EmailSummary {
	msg, err := mail.ReadMessage(bytes.NewReader(append(rawHeader, "\r\n\r\n"...)))
	if err != nil {
		return EmailSummary{UID: uid, Subject: "(unparseable header)"}
	}
	return EmailSummary{
		UID:       uid,
		Subject:   decodeMIMEHeader(msg.Header.Get("Subject")),
		From:      decodeMIMEHeader(msg.Header.Get("From")),
		To:        decodeMIMEHeader(msg.Header.Get("To")),
		Date:      strings.TrimSpace(msg.Header.Get("Date")),
		MessageID: strings.TrimSpace(msg.Header.Get("Message-ID")),
	}
}

func parseRawEmail(uid uint32, raw []byte) EmailMessage {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return EmailMessage{
			UID:     uid,
			Body:    strings.TrimSpace(string(raw)),
			RawSize: len(raw),
		}
	}
	body := extractEmailBody(msg.Header.Get("Content-Type"), msg.Header.Get("Content-Transfer-Encoding"), msg.Body)
	return EmailMessage{
		UID:       uid,
		Subject:   decodeMIMEHeader(msg.Header.Get("Subject")),
		From:      decodeMIMEHeader(msg.Header.Get("From")),
		To:        decodeMIMEHeader(msg.Header.Get("To")),
		Date:      strings.TrimSpace(msg.Header.Get("Date")),
		MessageID: strings.TrimSpace(msg.Header.Get("Message-ID")),
		Body:      strings.TrimSpace(body),
		RawSize:   len(raw),
	}
}

func extractEmailBody(contentType, transferEncoding string, r io.Reader) string {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = "text/plain"
	}
	if strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		boundary := params["boundary"]
		if boundary != "" {
			mr := multipart.NewReader(r, boundary)
			var plainText, htmlFallback string
			for {
				part, err := mr.NextPart()
				if err != nil {
					break
				}
				pt := part.Header.Get("Content-Type")
				pe := part.Header.Get("Content-Transfer-Encoding")
				pmt, _, _ := mime.ParseMediaType(pt)
				pmt = strings.ToLower(pmt)
				if strings.HasPrefix(pmt, "multipart/") {
					sub := extractEmailBody(pt, pe, part)
					if plainText == "" && sub != "" {
						plainText = sub
					}
					continue
				}
				decoded := decodeTransferBody(pe, part)
				if pmt == "" || pmt == "text/plain" {
					if plainText == "" {
						plainText = decoded
					}
				} else if pmt == "text/html" && htmlFallback == "" {
					htmlFallback = stripHTMLTags(decoded)
				}
			}
			if plainText != "" {
				return plainText
			}
			return htmlFallback
		}
	}
	text := decodeTransferBody(transferEncoding, r)
	if strings.EqualFold(mediaType, "text/html") {
		return stripHTMLTags(text)
	}
	return text
}

func decodeTransferBody(encoding string, r io.Reader) string {
	enc := strings.ToLower(strings.TrimSpace(encoding))
	var reader io.Reader = r
	switch enc {
	case "base64":
		reader = base64.NewDecoder(base64.StdEncoding, r)
	case "quoted-printable":
		reader = quotedprintable.NewReader(r)
	}
	raw, err := io.ReadAll(io.LimitReader(reader, 512<<10))
	if err != nil && len(raw) == 0 {
		return ""
	}
	return string(raw)
}

var reEmailHTMLTags = regexp.MustCompile(`<[^>]+>`)

func stripHTMLTags(s string) string {
	s = reEmailHTMLTags.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(s), " ")
}
