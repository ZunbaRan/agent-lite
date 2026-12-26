package imbridge

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

// emailMessage is a received email, read.
type emailMessage struct {
	header     mail.Header
	from       string // the address, lower case
	fromName   string
	subject    string
	messageID  string
	references []string // the chain before this message, oldest first
	date       time.Time
	text       string // whole, quotes included
	files      []Attachment
}

var (
	reMessageID = regexp.MustCompile(`<[^<>\s]{1,900}>`)
	wordDecoder = &mime.WordDecoder{CharsetReader: func(label string, r io.Reader) (io.Reader, error) {
		return charset.NewReaderLabel(label, r)
	}}
)

func decodeHeader(s string) string {
	if d, err := wordDecoder.DecodeHeader(s); err == nil {
		s = d
	}
	return strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " ")
}

func parseEmail(raw []byte) (*emailMessage, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("unreadable email")
	}
	h := msg.Header
	// One author, stated once: with several, checks here and what a person
	// sees could disagree on who wrote it.
	if len(h["From"]) != 1 {
		return nil, errors.New("email without a single From")
	}
	parser := mail.AddressParser{WordDecoder: wordDecoder}
	from, err := parser.ParseList(h.Get("From"))
	if err != nil || len(from) != 1 {
		return nil, errors.New("email without a single sender")
	}
	m := &emailMessage{header: h, from: strings.ToLower(from[0].Address), fromName: from[0].Name,
		subject: decodeHeader(h.Get("Subject")), messageID: reMessageID.FindString(h.Get("Message-Id"))}
	m.date, _ = h.Date()
	m.references = reMessageID.FindAllString(h.Get("References"), 200)
	if parent := reMessageID.FindString(h.Get("In-Reply-To")); parent != "" && !slices.Contains(m.references, parent) {
		m.references = append(m.references, parent)
	}
	budget := maxMediaBytes
	var plain, rich string
	m.walk(textproto.MIMEHeader(h), msg.Body, 0, &budget, &plain, &rich)
	m.text = plain
	if strings.TrimSpace(plain) == "" {
		m.text = htmlToText(rich)
	}
	return m, nil
}

// walk reads one MIME part. budget is what is left for files.
func (m *emailMessage) walk(h textproto.MIMEHeader, body io.Reader, depth int, budget *int, plain, rich *string) {
	if depth > 10 || len(m.files) > 50 {
		return
	}
	ct, params, err := mime.ParseMediaType(cmp.Or(h.Get("Content-Type"), "text/plain"))
	if err != nil {
		ct = cmp.Or(ct, "text/plain")
	}
	if strings.HasPrefix(ct, "multipart/") {
		mr := multipart.NewReader(body, params["boundary"])
		for {
			p, err := mr.NextRawPart()
			if err != nil {
				return // the end, or a cut-off message: what was read counts
			}
			m.walk(p.Header, p, depth+1, budget, plain, rich)
		}
	}
	switch strings.ToLower(strings.TrimSpace(h.Get("Content-Transfer-Encoding"))) {
	case "base64":
		body = base64.NewDecoder(base64.StdEncoding, &base64Cleaner{r: body})
	case "quoted-printable":
		body = quotedprintable.NewReader(body)
	}
	disp, dp, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
	name := decodeHeader(cmp.Or(dp["filename"], params["name"]))
	if disp != "attachment" && name == "" && (ct == "text/plain" || ct == "text/html") {
		data, _ := io.ReadAll(io.LimitReader(body, 4<<20))
		s := string(data)
		if cs := params["charset"]; cs != "" && !strings.EqualFold(cs, "utf-8") {
			if r, err := charset.NewReaderLabel(cs, bytes.NewReader(data)); err == nil {
				if d, err := io.ReadAll(r); err == nil {
					s = string(d)
				}
			}
		}
		s = strings.ToValidUTF8(strings.ReplaceAll(s, "\r\n", "\n"), "\uFFFD")
		dst := plain
		if ct == "text/html" {
			dst = rich
		}
		if *dst != "" {
			*dst += "\n"
		}
		*dst += s
		return
	}
	kind := AttachmentFile
	for _, k := range []AttachmentKind{AttachmentImage, AttachmentAudio, AttachmentVideo} {
		if strings.HasPrefix(ct, string(k)+"/") {
			kind = k
		}
	}
	if name == "" {
		name = "attachment"
		if ext, _ := mime.ExtensionsByType(ct); len(ext) > 0 {
			name += ext[0]
		}
	}
	att := Attachment{Kind: kind, Name: safeFileName(name), MimeType: ct}
	data, err := readLimited(body, int64(*budget))
	if errors.Is(err, errTooLarge) {
		att.Error = err.Error()
	} else {
		att.Data = data // what could be decoded of it
		*budget -= len(data)
	}
	m.files = append(m.files, att)
}

// base64Cleaner drops what does not belong into base64; some programs leave
// spaces and stray characters in.
type base64Cleaner struct{ r io.Reader }

func (c *base64Cleaner) Read(p []byte) (int, error) {
	for {
		n, err := c.r.Read(p)
		k := 0
		for _, b := range p[:n] {
			if b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '+' || b == '/' || b == '=' {
				p[k] = b
				k++
			}
		}
		if k > 0 || err != nil {
			return k, err
		}
	}
}

// automatic says why a message must not be answered: replies to machines
// make loops. "" is a person's email.
func (m *emailMessage) automatic(self string) string {
	h := m.header
	if v := strings.ToLower(strings.TrimSpace(h.Get("Auto-Submitted"))); v != "" && v != "no" {
		return "Auto-Submitted"
	}
	switch strings.ToLower(strings.TrimSpace(h.Get("Precedence"))) {
	case "bulk", "junk", "list", "auto_reply", "auto-reply":
		return "Precedence"
	}
	for _, k := range []string{"X-Loop", "X-Autoreply", "X-Autorespond", "X-Auto-Reply", "List-Id", "List-Unsubscribe", "Feedback-Id"} {
		if _, ok := h[textproto.CanonicalMIMEHeaderKey(k)]; ok {
			return k
		}
	}
	if m.from == strings.ToLower(self) {
		return "own address"
	}
	local, _, _ := strings.Cut(m.from, "@")
	switch local {
	case "mailer-daemon", "postmaster", "noreply", "no-reply", "donotreply", "do-not-reply", "bounce", "bounces":
		return "automatic sender"
	}
	if strings.TrimSpace(h.Get("Return-Path")) == "<>" {
		return "bounce"
	}
	if ct, _, _ := mime.ParseMediaType(h.Get("Content-Type")); ct == "multipart/report" {
		return "delivery report"
	}
	return ""
}

var reAuthResult = regexp.MustCompile(`(?i)(?:^|[;\s])(dmarc|spf|dkim)\s*=\s*([a-z]+)`)

// authentication is what our mail server found out about the sender: "pass",
// "fail", or "" when it says nothing. Only the topmost header is the
// server's; the rest came with the message.
func (m *emailMessage) authentication() string {
	hs := m.header["Authentication-Results"]
	if len(hs) == 0 {
		return ""
	}
	got := map[string]string{}
	for _, r := range reAuthResult.FindAllStringSubmatch(hs[0], -1) {
		k, v := strings.ToLower(r[1]), strings.ToLower(r[2])
		if got[k] != "pass" { // one good DKIM signature of several will do
			got[k] = v
		}
	}
	switch {
	case got["dmarc"] == "pass":
		return "pass"
	case got["dmarc"] == "fail":
		return "fail"
	case got["spf"] == "pass" || got["dkim"] == "pass":
		return ""
	case got["spf"] == "fail" || got["spf"] == "softfail" || got["dkim"] == "fail":
		return "fail"
	}
	return ""
}

// htmlToText is the readable text of an HTML mail, its quotes marked ">".
func htmlToText(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	z := html.NewTokenizer(strings.NewReader(s))
	var out []string
	var line strings.Builder
	quote, skip, pre := 0, 0, 0
	href := ""
	flush := func(blank bool) {
		t := line.String()
		if pre == 0 {
			t = strings.TrimSpace(t)
		}
		line.Reset()
		if t == "" && (!blank || len(out) > 0 && strings.Trim(out[len(out)-1], "> ") == "") {
			return
		}
		out = append(out, strings.Repeat(">", quote)+strings.TrimRight(strings.Repeat(" ", min(quote, 1))+t, " "))
	}
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		tok := z.Token()
		switch tt {
		case html.TextToken:
			if skip > 0 {
				continue
			}
			if pre > 0 {
				for i, l := range strings.Split(tok.Data, "\n") {
					if i > 0 {
						flush(true)
					}
					line.WriteString(l)
				}
				continue
			}
			t := strings.Join(strings.Fields(tok.Data), " ")
			lead := tok.Data != "" && strings.ContainsAny(tok.Data[:1], " \t\r\n")
			if (lead || t == "") && line.Len() > 0 && !strings.HasSuffix(line.String(), " ") {
				line.WriteByte(' ')
			}
			line.WriteString(t)
			if t != "" && strings.ContainsAny(tok.Data[len(tok.Data)-1:], " \t\r\n") {
				line.WriteByte(' ')
			}
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			end := tt == html.EndTagToken
			step := 1
			if end {
				step = -1
			}
			switch tok.Data {
			case "script", "style", "head", "title":
				if tt != html.SelfClosingTagToken {
					skip = max(skip+step, 0)
				}
			case "br":
				flush(true)
			case "p", "h1", "h2", "h3", "h4", "h5", "h6", "table":
				flush(false)
				flush(true)
			case "div", "tr", "ul", "ol", "section", "article":
				flush(false)
			case "li":
				flush(false)
				if !end {
					line.WriteString("- ")
				}
			case "td", "th":
				if end {
					line.WriteByte(' ')
				}
			case "pre":
				flush(false)
				pre = max(pre+step, 0)
			case "blockquote":
				flush(false)
				quote = min(max(quote+step, 0), 10)
			case "hr":
				flush(false)
			case "a":
				if !end {
					href = ""
					for _, a := range tok.Attr {
						if a.Key == "href" && strings.HasPrefix(a.Val, "http") {
							href = a.Val
						}
					}
				} else if href != "" {
					if !strings.Contains(line.String(), href) && len(href) < 500 {
						line.WriteString(" (" + href + ")")
					}
					href = ""
				}
			}
		}
	}
	flush(false)
	return strings.TrimSpace(strings.Join(out, "\n"))
}
