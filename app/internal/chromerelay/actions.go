package chromerelay

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Methods of the relay protocol, version 1.
const (
	MethodTabs       = "tabs"
	MethodOpen       = "open"
	MethodSnapshot   = "snapshot"
	MethodClick      = "click"
	MethodType       = "type"
	MethodSelect     = "select"
	MethodScroll     = "scroll"
	MethodScreenshot = "screenshot"
	MethodClose      = "close"
	MethodUpload     = "upload"

	methodProbe = "probe" // internal: describes a ref as it is right now
)

// Methods lists what Do accepts.
func Methods() []string {
	return []string{MethodTabs, MethodOpen, MethodSnapshot, MethodClick, MethodType, MethodSelect,
		MethodScroll, MethodScreenshot, MethodClose, MethodUpload}
}

const (
	maxURLBytes    = 8 << 10
	maxTextBytes   = 256 << 10
	maxUploadBytes = 10 << 20
	maxTabs        = 20 // per session
)

var (
	// ErrStaleRef means the element is gone; take a new snapshot.
	ErrStaleRef = errors.New("chromerelay: stale element ref")
	// ErrTabNotOwned means the session did not open that tab.
	ErrTabNotOwned = errors.New("chromerelay: tab was not opened by this session")
	// ErrPathNotApproved means the file was not approved for this session.
	ErrPathNotApproved = errors.New("chromerelay: file is not approved for upload in this session")
	// ErrBadRequest wraps invalid arguments.
	ErrBadRequest = errors.New("chromerelay: bad request")
)

// RemoteError is an error reported by the extension.
type RemoteError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *RemoteError) Error() string { return "chrome: " + e.Message + " (" + e.Code + ")" }

// Is matches ErrStaleRef by code.
func (e *RemoteError) Is(target error) bool { return target == ErrStaleRef && e.Code == "stale_ref" }

// Target is an element as the page has it at the moment of the action. A
// confirmation covers exactly one Target.
type Target struct {
	URL       string `json:"url"`
	Role      string `json:"role,omitempty"`
	Name      string `json:"name,omitempty"`
	Submits   bool   `json:"submits,omitempty"`   // activating it submits a form
	Sensitive bool   `json:"sensitive,omitempty"` // a password or card field
}

// ConfirmRequiredError stops an action the user has to approve. Retry with
// Action.Confirmed set to Target after they did.
type ConfirmRequiredError struct {
	Method string
	Reason string
	Target Target
	Path   string // upload: the file's real path, to show and then approve
}

func (e *ConfirmRequiredError) Error() string {
	return fmt.Sprintf("chromerelay: %s needs the user's confirmation: %s", e.Method, e.Reason)
}

// Action is one request from the agent.
type Action struct {
	Method string
	TabID  int
	URL    string // open
	Ref    string // click, type, select, upload; optional for scroll
	Text   string // type
	Append bool   // type: keep the existing text
	Submit bool   // type: submit the form afterwards
	Value  string // select: option value or label
	DeltaX int    // scroll
	DeltaY int
	Path   string // upload

	Confirmed *Target
}

// paymentHosts are matched with their subdomains.
var paymentHosts = []string{
	"paypal.com", "stripe.com", "alipay.com", "pay.weixin.qq.com", "wx.tenpay.com", "tenpay.com",
	"pay.google.com", "payments.google.com", "pay.amazon.com", "payments.amazon.com", "pay.apple.com",
	"squareup.com", "square.link", "adyen.com", "klarna.com", "afterpay.com", "affirm.com",
	"braintreegateway.com", "checkout.com", "paddle.com", "venmo.com", "wise.com", "cash.app",
	"unionpay.com", "95516.com", "shop.app", "pay.shopify.com", "coinbase.com", "revolut.com",
}

var (
	paymentPathRE = regexp.MustCompile(`(?i)/(checkout|payments?|pay|billing|cashier|place-?order)(/|$|\.)`)
	commitNameRE  = regexp.MustCompile(`(?i)\b(pay|buy|purchase|check ?out|place (your )?order|order now|subscribe|donate|send money|transfer)\b|支付|付款|购买|購買|下单|下單|提交订单|提交訂單|转账|轉帳|结算|結帳`)
)

// IsPaymentURL reports whether a page is a payment provider or a checkout page.
func IsPaymentURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	for _, p := range paymentHosts {
		if host == p || strings.HasSuffix(host, "."+p) {
			return true
		}
	}
	return paymentPathRE.MatchString(u.Path)
}

// confirmReason says why the user has to approve an action, or "".
func confirmReason(a Action, t Target) string {
	switch {
	case a.Method == MethodUpload:
		return "it uploads a file from this Mac"
	case t.Sensitive && a.Method == MethodType:
		return "it fills a password or payment card field"
	case t.Submits && a.Method == MethodClick, a.Submit && a.Method == MethodType:
		return "it submits a form"
	case IsPaymentURL(t.URL):
		return "the page is a payment or checkout page"
	case a.Method == MethodClick && commitNameRE.MatchString(t.Name):
		return "the button looks like a purchase or payment"
	}
	return ""
}

func badRequest(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrBadRequest, fmt.Sprintf(format, args...))
}

// validateWebURL accepts absolute http and https URLs without credentials.
func validateWebURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxURLBytes {
		return "", badRequest("url is missing or too long")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", badRequest("invalid url")
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return "", badRequest("only http:// and https:// URLs can be opened")
	}
	if u.Hostname() == "" || u.User != nil {
		return "", badRequest("url needs a host and must not carry credentials")
	}
	return u.String(), nil
}

// Do runs one action for a session and returns the extension's result.
func (h *Hub) Do(ctx context.Context, sessionID string, a Action) (json.RawMessage, error) {
	if !slices.Contains(Methods(), a.Method) {
		return nil, badRequest("unknown method %q (use %s)", a.Method, strings.Join(Methods(), ", "))
	}
	params := map[string]any{}
	switch a.Method {
	case MethodTabs:
		params["tab_ids"] = h.OwnedTabs(sessionID)
	case MethodOpen:
		clean, err := validateWebURL(a.URL)
		if err != nil {
			return nil, err
		}
		if len(h.OwnedTabs(sessionID)) >= maxTabs {
			return nil, badRequest("this session already has %d tabs open; close some first", maxTabs)
		}
		params["url"] = clean
	default:
		if !h.owns(sessionID, a.TabID) {
			return nil, fmt.Errorf("%w (tab_id %d); use open, or tabs to list yours", ErrTabNotOwned, a.TabID)
		}
		params["tab_id"] = a.TabID
	}

	switch a.Method {
	case MethodClick, MethodType, MethodSelect, MethodUpload:
		if strings.TrimSpace(a.Ref) == "" {
			return nil, badRequest("%s needs a ref from snapshot", a.Method)
		}
		params["ref"] = a.Ref
	case MethodScroll:
		if a.Ref != "" {
			params["ref"] = a.Ref
		} else if a.DeltaX == 0 && a.DeltaY == 0 {
			return nil, badRequest("scroll needs a ref or a non-zero delta")
		}
		params["delta_x"], params["delta_y"] = a.DeltaX, a.DeltaY
	}
	switch a.Method {
	case MethodType:
		if len(a.Text) > maxTextBytes {
			return nil, badRequest("text is longer than %d bytes", maxTextBytes)
		}
		params["text"], params["append"], params["submit"] = a.Text, a.Append, a.Submit
	case MethodSelect:
		params["value"] = a.Value
	}

	c, err := h.connected()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, h.callDeadline)
	defer cancel()

	uploadPath := ""
	if a.Method == MethodUpload {
		// Before the confirmation, so nobody approves an upload that can't be.
		if uploadPath, err = resolveUpload(a.Path); err != nil {
			return nil, err
		}
	}
	switch a.Method {
	case MethodClick, MethodType, MethodSelect, MethodUpload:
		target, err := h.probe(ctx, c, a)
		if err != nil {
			return nil, err
		}
		if reason := confirmReason(a, target); reason != "" && (a.Confirmed == nil || *a.Confirmed != target) {
			return nil, &ConfirmRequiredError{Method: a.Method, Reason: reason, Target: target, Path: uploadPath}
		}
		// The page may change between the probe and the action. The content
		// script compares and refuses rather than act on something else.
		params["expect"] = target
	}
	if a.Method == MethodUpload {
		file, err := h.readUpload(sessionID, a.Path)
		if err != nil {
			return nil, err
		}
		params["file"] = file
	}

	res, err := c.call(ctx, a.Method, params)
	if err != nil {
		return nil, err
	}
	switch a.Method {
	case MethodOpen:
		var opened struct {
			TabID int `json:"tab_id"`
		}
		if json.Unmarshal(res, &opened) != nil || opened.TabID <= 0 {
			return nil, &RemoteError{Code: "protocol", Message: "open returned no tab"}
		}
		h.own(c, sessionID, opened.TabID)
	case MethodClose:
		h.disown(a.TabID)
	}
	return res, nil
}

func (h *Hub) connected() (*client, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.closed:
		return nil, ErrClosed
	case h.client == nil:
		return nil, ErrNotConnected
	}
	return h.client, nil
}

func (h *Hub) probe(ctx context.Context, c *client, a Action) (Target, error) {
	raw, err := c.call(ctx, methodProbe, map[string]any{"tab_id": a.TabID, "ref": a.Ref})
	if err != nil {
		return Target{}, err
	}
	var t Target
	if err := json.Unmarshal(raw, &t); err != nil {
		return Target{}, &RemoteError{Code: "protocol", Message: "unreadable element description"}
	}
	return t, nil
}

// ---------- tab ownership ----------

// OwnedTabs lists the tabs a session opened, in ascending order.
func (h *Hub) OwnedTabs(sessionID string) []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]int, 0, len(h.tabs[sessionID]))
	for id := range h.tabs[sessionID] {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func (h *Hub) owns(sessionID string, tabID int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tabs[sessionID][tabID]
}

// own records a tab, unless the extension that opened it is gone already.
func (h *Hub) own(c *client, sessionID string, tabID int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.client != c {
		return
	}
	if h.tabs[sessionID] == nil {
		h.tabs[sessionID] = map[int]bool{}
	}
	h.tabs[sessionID][tabID] = true
}

func (h *Hub) disown(tabID int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.disownLocked(tabID)
}

func (h *Hub) disownLocked(tabID int) {
	for id, tabs := range h.tabs {
		delete(tabs, tabID)
		if len(tabs) == 0 {
			delete(h.tabs, id)
		}
	}
}

func (h *Hub) handleEvent(c *client, m message) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.client != c || m.TabID <= 0 {
		return
	}
	switch m.Event {
	case "tab_closed":
		h.disownLocked(m.TabID)
	case "tab_opened":
		// A page in an owned tab opened another one: it belongs to the same
		// session. Tabs that nobody owns stay the user's.
		for _, tabs := range h.tabs {
			if tabs[m.TabID] {
				return
			}
		}
		for _, tabs := range h.tabs {
			if tabs[m.OpenerTabID] {
				tabs[m.TabID] = true
				return
			}
		}
	}
}

// EndSession closes a session's tabs, as far as Chrome is reachable, and drops
// its upload approvals.
func (h *Hub) EndSession(ctx context.Context, sessionID string) {
	h.mu.Lock()
	c := h.client
	tabs := h.tabs[sessionID]
	delete(h.tabs, sessionID)
	delete(h.uploads, sessionID)
	h.mu.Unlock()
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, h.callDeadline)
	defer cancel()
	for id := range tabs {
		_, _ = c.call(ctx, MethodClose, map[string]any{"tab_id": id})
	}
}

// ---------- uploads ----------

// resolveUpload returns the real path of a regular file.
func resolveUpload(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", badRequest("upload path must be absolute")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("chromerelay: upload: %w", err)
	}
	fi, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("chromerelay: upload: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", badRequest("only regular files can be uploaded")
	}
	if fi.Size() > maxUploadBytes {
		return "", badRequest("file is larger than %d MB", maxUploadBytes>>20)
	}
	return resolved, nil
}

// ApproveUpload lets a session upload one file and returns its real path. Call
// it only on the user's say-so.
func (h *Hub) ApproveUpload(sessionID, path string) (string, error) {
	resolved, err := resolveUpload(path)
	if err != nil {
		return "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.uploads[sessionID] == nil {
		h.uploads[sessionID] = map[string]struct{}{}
	}
	h.uploads[sessionID][resolved] = struct{}{}
	return resolved, nil
}

// approvedUpload resolves path again, so a symlink swapped after the approval
// leads to a path nobody approved.
func (h *Hub) approvedUpload(sessionID, path string) (string, error) {
	resolved, err := resolveUpload(path)
	if err != nil {
		return "", err
	}
	h.mu.Lock()
	_, ok := h.uploads[sessionID][resolved]
	h.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrPathNotApproved, resolved)
	}
	return resolved, nil
}

type uploadFile struct {
	Name string `json:"name"`
	Data string `json:"data"` // base64
}

func (h *Hub) readUpload(sessionID, path string) (uploadFile, error) {
	resolved, err := h.approvedUpload(sessionID, path)
	if err != nil {
		return uploadFile{}, err
	}
	f, err := os.Open(resolved)
	if err != nil {
		return uploadFile{}, fmt.Errorf("chromerelay: upload: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxUploadBytes+1))
	if err != nil {
		return uploadFile{}, fmt.Errorf("chromerelay: upload: %w", err)
	}
	if len(data) > maxUploadBytes {
		return uploadFile{}, badRequest("file is larger than %d MB", maxUploadBytes>>20)
	}
	return uploadFile{Name: filepath.Base(resolved), Data: base64.StdEncoding.EncodeToString(data)}, nil
}
