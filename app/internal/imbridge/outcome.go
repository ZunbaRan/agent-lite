package imbridge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// SendOutcome says what is known about a message we tried to send. The three
// states follow Agent Lite's feishubridge ("sent" / "failed" / "unknown"): a send
// that timed out may well have arrived, so it is never repeated blindly.
// MIT License, Copyright (c) 2025-2026 yetone.
type SendOutcome string

const (
	// SendOutcomeSent: the platform accepted the message.
	SendOutcomeSent SendOutcome = "sent"
	// SendOutcomeFailed: the message certainly did not go out.
	SendOutcomeFailed SendOutcome = "failed"
	// SendOutcomeUnknown: it may have gone out, whole or in part.
	SendOutcomeUnknown SendOutcome = "unknown"
)

// SendResult is the outcome of one send.
type SendResult struct {
	Outcome   SendOutcome
	MessageID string // the last message sent
	Err       error
}

// Retryable reports whether sending again cannot produce a duplicate and may
// succeed.
func (r SendResult) Retryable() bool {
	if r.Outcome != SendOutcomeFailed {
		return false
	}
	var ae *apiError
	if errors.As(r.Err, &ae) {
		return ae.Status == http.StatusTooManyRequests
	}
	return isDialError(r.Err)
}

func sentResult(id string) SendResult { return SendResult{Outcome: SendOutcomeSent, MessageID: id} }

func failedResult(err error) SendResult { return SendResult{Outcome: SendOutcomeFailed, Err: err} }

// resultOf classifies err from a send request.
func resultOf(id string, err error) SendResult {
	if err == nil {
		return sentResult(id)
	}
	return SendResult{Outcome: outcomeOf(err), Err: err}
}

// sendParts sends parts in order and stops at the first that does not go
// out. Once a part is out, a failure is Unknown: repeating the whole would
// repeat that part.
func sendParts(parts []string, send func(i int, part string) (string, error)) SendResult {
	last := ""
	for i, p := range parts {
		id, err := send(i, p)
		if err != nil {
			r := resultOf(last, err)
			r.MessageID = last
			if i > 0 {
				r.Outcome = SendOutcomeUnknown
			}
			return r
		}
		if id != "" {
			last = id
		}
	}
	return sentResult(last)
}

// apiError is an answer in which a platform refused a request.
type apiError struct {
	Platform   string
	Op         string
	Status     int    // HTTP status
	Code       string // the platform's own code
	Msg        string
	RetryAfter time.Duration
}

func (e *apiError) Error() string {
	msg := strings.TrimSpace(e.Msg)
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Code != "" {
		return fmt.Sprintf("%s %s error (%s): %s", e.Platform, e.Op, e.Code, msg)
	}
	return fmt.Sprintf("%s %s HTTP %d: %s", e.Platform, e.Op, e.Status, msg)
}

func outcomeOf(err error) SendOutcome {
	if err == nil {
		return SendOutcomeSent
	}
	var ae *apiError
	if errors.As(err, &ae) {
		if ae.Status >= 500 {
			return SendOutcomeUnknown // it may have failed after accepting
		}
		return SendOutcomeFailed
	}
	if isDialError(err) || errors.Is(err, errNotSent) {
		return SendOutcomeFailed
	}
	return SendOutcomeUnknown
}

// errNotSent marks an error raised before a request left.
var errNotSent = errors.New("not sent")

type notSentError struct{ err error }

func (e notSentError) Error() string        { return e.err.Error() }
func (e notSentError) Unwrap() error        { return e.err }
func (e notSentError) Is(target error) bool { return target == errNotSent }

func notSent(err error) error {
	if err == nil {
		return nil
	}
	return notSentError{err}
}

func isDialError(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	var dns *net.DNSError
	return errors.As(err, &dns)
}

// stripURL drops the *url.Error around err: its text holds the request URL,
// and with it a token or ticket.
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	return err
}

// secretError hides secrets in an error's text. It still unwraps to the
// cause, whose URL stripURL has removed.
type secretError struct {
	msg string
	err error
}

func (e *secretError) Error() string { return e.msg }
func (e *secretError) Unwrap() error { return e.err }

// redactError removes the request URL and every secret from err.
func redactError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	hadURL := errors.As(err, &ue)
	full := err.Error()
	msg := full
	if hadURL && ue.Err != nil {
		msg = strings.ReplaceAll(msg, ue.Error(), ue.Err.Error())
		err = ue.Err
	}
	msg = redactString(msg, secrets...)
	if msg == full {
		return err
	}
	return &secretError{msg: msg, err: err}
}

func redactString(s string, secrets ...string) string {
	for _, x := range secrets {
		if len(x) < 4 {
			continue
		}
		s = strings.ReplaceAll(s, x, "[redacted]")
		if q := url.QueryEscape(x); q != x {
			s = strings.ReplaceAll(s, q, "[redacted]")
		}
		if q := url.PathEscape(x); q != x {
			s = strings.ReplaceAll(s, q, "[redacted]")
		}
	}
	return s
}

// expBackoff is lo·2^(n-1), at most hi.
func expBackoff(n int, lo, hi time.Duration) time.Duration {
	d := lo
	for i := 1; i < n && d < hi; i++ {
		d *= 2
	}
	return min(d, hi)
}

// readLimited reads r whole and refuses more than limit bytes.
func readLimited(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errTooLarge
	}
	return b, nil
}

var errTooLarge = errors.New("larger than the size limit")

// maxMediaBytes caps every attachment.
const maxMediaBytes = 20 << 20

// fetchMedia GETs an attachment of at most maxMediaBytes.
func fetchMedia(ctx context.Context, hc *http.Client, req *http.Request) ([]byte, http.Header, error) {
	resp, err := hc.Do(req.WithContext(ctx))
	if err != nil {
		return nil, nil, stripURL(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, nil, fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxMediaBytes {
		return nil, nil, errTooLarge
	}
	b, err := readLimited(resp.Body, maxMediaBytes)
	return b, resp.Header, err
}

// parseRetryAfter reads a Retry-After value in (fractional) seconds.
func parseRetryAfter(v string) time.Duration {
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || f <= 0 || f > 86400 {
		return 0
	}
	return time.Duration(f * float64(time.Second))
}

// trustedHost reports whether raw is an https URL on one of the domains, or
// on the host of base (the configured API, which tests replace).
func trustedHost(raw, base string, domains ...string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	if b, err := url.Parse(base); err == nil && b.Host == u.Host && b.Scheme == u.Scheme {
		return true
	}
	if u.Scheme != "https" && u.Scheme != "wss" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	for _, d := range domains {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}
