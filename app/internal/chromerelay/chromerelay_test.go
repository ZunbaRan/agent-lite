package chromerelay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/lanhub"
)

const (
	extA = "abcdefghijklmnopabcdefghijklmnop"
	extB = "ponmlkjihgfedcbaponmlkjihgfedcba"
)

func startHub(t *testing.T, cfg Config, tune func(*Hub)) *Hub {
	t.Helper()
	h, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if tune != nil {
		tune(h)
	}
	if err := h.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

// post sends a pairing request and returns the status and body.
func post(t *testing.T, h *Hub, origin, code, id string) (int, string) {
	t.Helper()
	body, _ := json.Marshal(pairRequest{Code: code, ExtensionID: id})
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d%s", h.Status().Port, pairPath), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

func pairWith(t *testing.T, h *Hub, id string) string {
	t.Helper()
	p, err := h.StartPairing(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	code, body := post(t, h, "chrome-extension://"+id, p.Code, id)
	var res pairResponse
	if code != http.StatusOK || json.Unmarshal([]byte(body), &res) != nil || len(res.Credential) < 40 {
		t.Fatalf("pairing: %d %q", code, body)
	}
	return res.Credential
}

func dial(t *testing.T, h *Hub, id string) (*lanhub.WSConn, error) {
	t.Helper()
	headers := map[string]string{}
	if id != "" {
		headers["Origin"] = "chrome-extension://" + id
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ws, err := lanhub.DialWS(ctx, fmt.Sprintf("ws://127.0.0.1:%d%s", h.Status().Port, wsPath), headers)
	if err == nil {
		t.Cleanup(func() { _ = ws.Close() })
	}
	return ws, err
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// fakeChrome plays the extension.
type fakeChrome struct {
	ws *lanhub.WSConn

	mu      sync.Mutex
	calls   []string
	params  map[string]map[string]any // last params by method
	targets []Target                  // probe answers; the last one repeats
	nextTab int
	fail    map[string]*RemoteError
	mute    bool // no pongs, no results
	bye     string
}

func connectChrome(t *testing.T, h *Hub, id, credential, session string) *fakeChrome {
	t.Helper()
	ws, err := dial(t, h, id)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeChrome{ws: ws, params: map[string]map[string]any{}, nextTab: 100, fail: map[string]*RemoteError{},
		targets: []Target{{URL: "https://example.com/", Role: "link", Name: "Docs"}}}
	if err := ws.SendReliable(message{Type: "auth", Credential: credential, BrowserSession: session}); err != nil {
		t.Fatal(err)
	}
	go f.serve()
	waitFor(t, "the extension", func() bool { return h.Status().Connected || f.reason() != "" })
	return f
}

func (f *fakeChrome) reason() string { f.mu.Lock(); defer f.mu.Unlock(); return f.bye }

func (f *fakeChrome) serve() {
	for {
		raw, err := f.ws.ReadMessage()
		if err != nil {
			return
		}
		var m struct {
			Type   string         `json:"type"`
			ID     int64          `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
			Reason string         `json:"reason"`
		}
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		f.mu.Lock()
		mute := f.mute
		out := message{Type: "result", ID: m.ID, OK: true, Result: json.RawMessage(`{}`)}
		switch m.Type {
		case "bye":
			f.bye = m.Reason
		case "ping":
			out = message{Type: "pong"}
		case "cmd":
			f.calls = append(f.calls, m.Method)
			f.params[m.Method] = m.Params
			if e := f.fail[m.Method]; e != nil {
				out.OK, out.Error = false, e
			} else if m.Method == MethodOpen {
				f.nextTab++
				out.Result = json.RawMessage(fmt.Sprintf(`{"tab_id":%d,"url":%q}`, f.nextTab, m.Params["url"]))
			} else if m.Method == methodProbe {
				out.Result, _ = json.Marshal(f.targets[0])
				if len(f.targets) > 1 {
					f.targets = f.targets[1:]
				}
			}
		}
		f.mu.Unlock()
		if !mute && (m.Type == "ping" || m.Type == "cmd") {
			_ = f.ws.SendReliable(out)
		}
	}
}

func (f *fakeChrome) set(fn func()) { f.mu.Lock(); fn(); f.mu.Unlock() }

func (f *fakeChrome) called(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == method {
			n++
		}
	}
	return n
}

func ready(t *testing.T) (*Hub, *fakeChrome) {
	t.Helper()
	h := startHub(t, Config{}, nil)
	return h, connectChrome(t, h, extA, pairWith(t, h, extA), "chrome-1")
}

func open(t *testing.T, h *Hub, session string) int {
	t.Helper()
	raw, err := h.Do(context.Background(), session, Action{Method: MethodOpen, URL: "https://example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		TabID int `json:"tab_id"`
	}
	_ = json.Unmarshal(raw, &res)
	return res.TabID
}

func TestOnlyLoopbackAddresses(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.168.1.5:80", "example.com:80", "nonsense"} {
		if _, err := New(Config{Addr: addr}); err == nil {
			t.Errorf("%q accepted", addr)
		}
	}
}

func TestPairingNeedsTheCodeAndAnExtensionOrigin(t *testing.T) {
	h := startHub(t, Config{}, nil)
	if code, _ := post(t, h, "chrome-extension://"+extA, "000000", extA); code != http.StatusForbidden {
		t.Errorf("pairing without an open window: %d", code)
	}
	p, err := h.StartPairing(time.Minute)
	if err != nil || len(p.Code) != 6 || p.Port != h.Status().Port {
		t.Fatalf("%+v %v", p, err)
	}
	for name, c := range map[string]struct{ origin, id string }{
		"a web page":           {"https://evil.example", extA},
		"no origin":            {"", extA},
		"the listener itself":  {fmt.Sprintf("http://127.0.0.1:%d", p.Port), extA},
		"another extension ID": {"chrome-extension://" + extB, extA},
		"a malformed ID":       {"chrome-extension://nope", "nope"},
	} {
		if code, body := post(t, h, c.origin, p.Code, c.id); code != http.StatusForbidden || strings.Contains(body, "credential") {
			t.Errorf("%s: %d %q", name, code, body)
		}
	}
	if code, body := post(t, h, "chrome-extension://"+extA, p.Code, extA); code != http.StatusOK || !strings.Contains(body, "credential") {
		t.Fatalf("the right code: %d %q", code, body)
	}
	if code, _ := post(t, h, "chrome-extension://"+extB, p.Code, extB); code != http.StatusForbidden {
		t.Errorf("the code worked twice: %d", code)
	}
	if st := h.Status(); !st.Paired || st.ExtensionID != extA || st.PairingActive {
		t.Errorf("status %+v", st)
	}
}

func TestPairingCodeDiesAfterWrongGuessesAndTime(t *testing.T) {
	h := startHub(t, Config{}, nil)
	p, _ := h.StartPairing(time.Minute)
	wrong := "000000"
	if p.Code == wrong {
		wrong = "111111"
	}
	for range maxPairingTries {
		post(t, h, "chrome-extension://"+extA, wrong, extA)
	}
	if code, _ := post(t, h, "chrome-extension://"+extA, p.Code, extA); code != http.StatusForbidden {
		t.Errorf("code survived %d wrong guesses: %d", maxPairingTries, code)
	}
	p, _ = h.StartPairing(time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	if code, _ := post(t, h, "chrome-extension://"+extA, p.Code, extA); code != http.StatusForbidden {
		t.Errorf("expired code: %d", code)
	}
}

func TestNoRouteServesTheCredential(t *testing.T) {
	h := startHub(t, Config{}, nil)
	credential := pairWith(t, h, extA)
	for _, path := range []string{"/", "/token", "/status", "/relay", "/relay/token", pairPath, wsPath} {
		res, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d%s", h.Status().Port, path))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode < 400 || strings.Contains(string(body), credential) {
			t.Errorf("GET %s: %d %q", path, res.StatusCode, body)
		}
	}
	if raw, _ := json.Marshal(h.Status()); strings.Contains(string(raw), credential) {
		t.Error("status leaks the credential")
	}
}

func TestSocketNeedsPinnedOriginAndCredential(t *testing.T) {
	h := startHub(t, Config{}, nil)
	credential := pairWith(t, h, extA)
	for _, id := range []string{"", extB} {
		if _, err := dial(t, h, id); err == nil {
			t.Errorf("origin %q got a socket", id)
		}
	}
	if f := connectChrome(t, h, extA, "guess", "s"); f.reason() != "unauthorized" || h.Status().Connected {
		t.Errorf("wrong credential: bye %q", f.reason())
	}
	connectChrome(t, h, extA, credential, "s")
	if !h.Status().Connected {
		t.Error("the right credential was refused")
	}
}

func TestRevokeAndRePair(t *testing.T) {
	h, f := ready(t)
	open(t, h, "s1")
	if err := h.Revoke(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "bye", func() bool { return f.reason() == "revoked" })
	if st := h.Status(); st.Connected || st.Paired || len(h.OwnedTabs("s1")) != 0 {
		t.Errorf("after revoke %+v", st)
	}
	if _, err := dial(t, h, extA); err == nil {
		t.Error("a revoked extension still gets a socket")
	}

	// Pairing another extension unpins the first.
	pairWith(t, h, extA)
	credB := pairWith(t, h, extB)
	if _, err := dial(t, h, extA); err == nil {
		t.Error("the replaced extension still gets a socket")
	}
	connectChrome(t, h, extB, credB, "s")
}

func TestPairingSurvivesRestartWithoutStoringTheCredential(t *testing.T) {
	state := filepath.Join(t.TempDir(), "relay", "pairing.json")
	h := startHub(t, Config{StatePath: state}, nil)
	credential := pairWith(t, h, extA)
	port := h.Status().Port
	_ = h.Close()

	raw, err := os.ReadFile(state)
	if err != nil || strings.Contains(string(raw), credential) {
		t.Fatalf("state file %q %v", raw, err)
	}
	if fi, _ := os.Stat(state); fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("state file mode %v", fi.Mode())
	}
	again := startHub(t, Config{StatePath: state}, nil)
	if again.Status().Port != port {
		t.Errorf("port moved from %d to %d", port, again.Status().Port)
	}
	connectChrome(t, again, extA, credential, "s")
}

func TestSessionsOwnOnlyTheirTabs(t *testing.T) {
	h, f := ready(t)
	ctx := context.Background()
	tab := open(t, h, "s1")
	other := open(t, h, "s2")
	for _, a := range []Action{
		{Method: MethodSnapshot, TabID: other},
		{Method: MethodClose, TabID: other},
		{Method: MethodScreenshot, TabID: 7}, // a tab of the user
	} {
		if _, err := h.Do(ctx, "s1", a); !errors.Is(err, ErrTabNotOwned) {
			t.Errorf("%s on tab %d: %v", a.Method, a.TabID, err)
		}
	}
	if f.called(MethodSnapshot)+f.called(MethodClose)+f.called(MethodScreenshot) != 0 {
		t.Error("a refused action reached Chrome")
	}

	// A tab opened by an owned tab follows its opener; the user's don't.
	_ = f.ws.SendReliable(message{Type: "event", Event: "tab_opened", TabID: 300, OpenerTabID: tab})
	_ = f.ws.SendReliable(message{Type: "event", Event: "tab_opened", TabID: 301, OpenerTabID: 7})
	_ = f.ws.SendReliable(message{Type: "event", Event: "tab_opened", TabID: other, OpenerTabID: tab})
	_ = f.ws.SendReliable(message{Type: "event", Event: "tab_closed", TabID: tab})
	waitFor(t, "events", func() bool { return slices.Equal(h.OwnedTabs("s1"), []int{300}) })
	if !slices.Equal(h.OwnedTabs("s2"), []int{other}) {
		t.Errorf("s2 owns %v", h.OwnedTabs("s2"))
	}

	h.EndSession(ctx, "s1")
	if f.called(MethodClose) != 1 || len(h.OwnedTabs("s1")) != 0 {
		t.Error("EndSession left tabs behind")
	}
}

func TestTabIDsAreForgottenWhenChromeRestarts(t *testing.T) {
	h := startHub(t, Config{}, nil)
	credential := pairWith(t, h, extA)
	connectChrome(t, h, extA, credential, "chrome-1")
	tab := open(t, h, "s1")

	again := connectChrome(t, h, extA, credential, "chrome-1") // the worker was only suspended
	waitFor(t, "the new socket", func() bool {
		_, err := h.Do(context.Background(), "s1", Action{Method: MethodSnapshot, TabID: tab})
		return err == nil && again.called(MethodSnapshot) > 0
	})
	connectChrome(t, h, extA, credential, "chrome-2") // tab numbers started over
	waitFor(t, "tabs to be dropped", func() bool { return len(h.OwnedTabs("s1")) == 0 })
}

func TestOnlyWebURLs(t *testing.T) {
	h, f := ready(t)
	for _, u := range []string{"", "file:///etc/passwd", "chrome://settings", "javascript:alert(1)", "data:text/html,x",
		"chrome-extension://" + extA + "/popup.html", "//example.com", "https://user:pw@example.com", "https://"} {
		if _, err := h.Do(context.Background(), "s", Action{Method: MethodOpen, URL: u}); !errors.Is(err, ErrBadRequest) {
			t.Errorf("open %q: %v", u, err)
		}
	}
	if f.called(MethodOpen) != 0 {
		t.Error("a bad URL reached Chrome")
	}
}

func TestRiskyActionsNeedAConfirmationOfTheSameTarget(t *testing.T) {
	h, f := ready(t)
	ctx := context.Background()
	tab := open(t, h, "s")
	do := func(a Action, targets ...Target) error {
		f.set(func() { f.targets = targets })
		a.TabID, a.Ref = tab, "r1"
		_, err := h.Do(ctx, "s", a)
		return err
	}
	page := "https://shop.example/cart"
	safe := Target{URL: page, Role: "link", Name: "Details"}
	send := Target{URL: page, Role: "button", Name: "Send", Submits: true}

	for name, c := range map[string]struct {
		a    Action
		t    Target
		want bool
	}{
		"plain click":        {Action{Method: MethodClick}, safe, false},
		"plain typing":       {Action{Method: MethodType, Text: "x"}, Target{URL: page, Role: "textbox"}, false},
		"submit button":      {Action{Method: MethodClick}, send, true},
		"typing and submit":  {Action{Method: MethodType, Text: "x", Submit: true}, Target{URL: page}, true},
		"password":           {Action{Method: MethodType, Text: "x"}, Target{URL: page, Sensitive: true}, true},
		"payment host":       {Action{Method: MethodSelect, Value: "x"}, Target{URL: "https://www.paypal.com/x"}, true},
		"checkout path":      {Action{Method: MethodClick}, Target{URL: "https://shop.example/checkout/1"}, true},
		"scripted buy":       {Action{Method: MethodClick}, Target{URL: page, Role: "button", Name: "Buy now"}, true},
		"scripted buy in zh": {Action{Method: MethodClick}, Target{URL: page, Role: "button", Name: "立即支付"}, true},
		"look-alike host":    {Action{Method: MethodClick}, Target{URL: "https://notpaypal.com/x", Name: "Payload docs"}, false},
	} {
		before := f.called(c.a.Method)
		err := do(c.a, c.t)
		var need *ConfirmRequiredError
		if errors.As(err, &need) != c.want || (!c.want && err != nil) {
			t.Errorf("%s: %v", name, err)
		}
		if ran := f.called(c.a.Method) > before; ran == c.want {
			t.Errorf("%s: reached the page = %v", name, ran)
		}
	}

	if err := do(Action{Method: MethodClick, Confirmed: &send}, send); err != nil {
		t.Errorf("confirmed click: %v", err)
	}
	f.set(func() {
		if exp, _ := f.params[MethodClick]["expect"].(map[string]any); exp["name"] != "Send" || exp["url"] != page {
			t.Errorf("the page must be told what was confirmed, got %v", exp)
		}
	})
	swapped := send
	swapped.Name = "Delete account"
	var need *ConfirmRequiredError
	if err := do(Action{Method: MethodClick, Confirmed: &send}, swapped); !errors.As(err, &need) || need.Target.Name != "Delete account" {
		t.Errorf("a confirmation carried over to another button: %v", err)
	}
}

func TestStaleRefIsRecognizable(t *testing.T) {
	h, f := ready(t)
	tab := open(t, h, "s")
	f.set(func() { f.fail[methodProbe] = &RemoteError{Code: "stale_ref", Message: "gone"} })
	_, err := h.Do(context.Background(), "s", Action{Method: MethodClick, TabID: tab, Ref: "old-1"})
	if !errors.Is(err, ErrStaleRef) || f.called(MethodClick) != 0 {
		t.Errorf("%v", err)
	}
}

func TestUploadsNeedAnApprovedPath(t *testing.T) {
	h, f := ready(t)
	ctx := context.Background()
	tab := open(t, h, "s")
	dir := t.TempDir()
	file, secret := filepath.Join(dir, "cv.pdf"), filepath.Join(dir, "id_rsa")
	link := filepath.Join(dir, "link.pdf")
	for p, data := range map[string]string{file: "my cv", secret: "private"} {
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(file, link); err != nil {
		t.Skip("no symlinks here")
	}
	upload := Action{Method: MethodUpload, TabID: tab, Ref: "r1", Path: link}
	_, err := h.Do(ctx, "s", upload)
	var need *ConfirmRequiredError
	if !errors.As(err, &need) || filepath.Base(need.Path) != "cv.pdf" {
		t.Fatalf("an upload must be confirmed with its real path: %v", err)
	}
	upload.Confirmed = &need.Target
	if _, err := h.Do(ctx, "s", upload); !errors.Is(err, ErrPathNotApproved) {
		t.Errorf("unapproved path: %v", err)
	}
	if _, err := h.ApproveUpload("other", link); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Do(ctx, "s", upload); !errors.Is(err, ErrPathNotApproved) {
		t.Errorf("another session's approval counted: %v", err)
	}
	if _, err := h.ApproveUpload("s", link); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Do(ctx, "s", upload); err != nil {
		t.Fatalf("approved upload: %v", err)
	}
	f.set(func() {
		sent, _ := f.params[MethodUpload]["file"].(map[string]any)
		if sent["name"] != "cv.pdf" || sent["data"] != base64.StdEncoding.EncodeToString([]byte("my cv")) {
			t.Errorf("sent %v", sent)
		}
	})

	// The link now leads elsewhere; the approval was for the file.
	_ = os.Remove(link)
	_ = os.Symlink(secret, link)
	if _, err := h.Do(ctx, "s", upload); !errors.Is(err, ErrPathNotApproved) {
		t.Errorf("swapped symlink: %v", err)
	}
	if _, err := h.ApproveUpload("s", dir); err == nil {
		t.Error("a folder was approved")
	}
	if f.called(MethodUpload) != 1 {
		t.Errorf("%d uploads reached the page", f.called(MethodUpload))
	}
}

func TestSilentExtensionIsEvictedAndCallsFail(t *testing.T) {
	h := startHub(t, Config{}, func(h *Hub) { h.pingEvery, h.evictAfter = 20*time.Millisecond, 120*time.Millisecond })
	f := connectChrome(t, h, extA, pairWith(t, h, extA), "s")
	time.Sleep(250 * time.Millisecond)
	if !h.Status().Connected {
		t.Fatal("an extension that answers pings was evicted")
	}
	tab := open(t, h, "s")
	f.set(func() { f.mute = true })
	if _, err := h.Do(context.Background(), "s", Action{Method: MethodSnapshot, TabID: tab}); !errors.Is(err, ErrNotConnected) {
		t.Errorf("a waiting call must fail on eviction: %v", err)
	}
	if h.Status().Connected {
		t.Error("a silent extension stayed connected")
	}
}

func TestExportExtension(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ext")
	for range 2 { // exporting again updates in place
		if err := ExportExtension(dir); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Version    int    `json:"manifest_version"`
		Name       string `json:"name"`
		Background struct {
			Worker string `json:"service_worker"`
		} `json:"background"`
		Action struct {
			Popup string `json:"default_popup"`
		} `json:"action"`
	}
	if err := json.Unmarshal(raw, &m); err != nil || m.Version != 3 || m.Name != extensionName {
		t.Fatalf("%+v %v", m, err)
	}
	for _, name := range []string{m.Background.Worker, m.Action.Popup, "content.js", "popup.js"} {
		if fi, err := os.Stat(filepath.Join(dir, name)); err != nil || fi.Size() == 0 {
			t.Errorf("%s: %v", name, err)
		}
	}

	mine := t.TempDir()
	_ = os.WriteFile(filepath.Join(mine, "thesis.txt"), []byte("x"), 0o600)
	if err := ExportExtension(mine); err == nil {
		t.Error("exported over someone's files")
	}
	if err := ExportExtension("relative/dir"); err == nil {
		t.Error("relative path accepted")
	}
}
