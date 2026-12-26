package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/chromerelay"
	"agentlite/internal/imbridge"
	"agentlite/internal/lanhub"
	"agentlite/internal/store"
)

const relayExtensionID = "abcdefghijklmnopabcdefghijklmnop"

// fakeRelayPage answers for the extension: one page with one element.
type fakeRelayPage struct {
	mu     sync.Mutex
	target chromerelay.Target
	ran    []string
}

func (p *fakeRelayPage) show(t chromerelay.Target) { p.mu.Lock(); p.target = t; p.mu.Unlock() }

func (p *fakeRelayPage) count(method string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, m := range p.ran {
		if m == method {
			n++
		}
	}
	return n
}

func (p *fakeRelayPage) answer(method string) any {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ran = append(p.ran, method)
	switch method {
	case "open":
		return map[string]any{"tab_id": 11}
	case "probe":
		return p.target
	case "screenshot":
		return map[string]any{"url": p.target.URL, "data": base64.StdEncoding.EncodeToString([]byte("jpeg"))}
	}
	return map[string]any{"done": method}
}

func pairRelay(p chromerelay.Pairing) (credential string, err error) {
	body, _ := json.Marshal(map[string]string{"code": p.Code, "extension_id": relayExtensionID})
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/relay/pair", p.Port), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "chrome-extension://"+relayExtensionID)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var out struct {
		Credential string `json:"credential"`
	}
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("pairing answered %d", res.StatusCode)
	}
	err = json.NewDecoder(res.Body).Decode(&out)
	return out.Credential, err
}

func (p *fakeRelayPage) connect(port int, credential string) (*lanhub.WSConn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ws, err := lanhub.DialWS(ctx, fmt.Sprintf("ws://127.0.0.1:%d/relay/ws", port),
		map[string]string{"Origin": "chrome-extension://" + relayExtensionID})
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			raw, err := ws.ReadMessage()
			if err != nil {
				return
			}
			var m struct {
				Type   string `json:"type"`
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(raw, &m) == nil && m.Type == "cmd" {
				_ = ws.SendReliable(map[string]any{"type": "result", "id": m.ID, "ok": true, "result": p.answer(m.Method)})
			}
		}
	}()
	return ws, ws.SendReliable(map[string]any{"type": "auth", "credential": credential, "browser_session": "b1"})
}

func toolServer(t *testing.T, ui UI) *Server {
	t.Helper()
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, err := apps.Open(dir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return New(data, capability.New(), ui)
}

func relayHub(t *testing.T) *chromerelay.Hub {
	t.Helper()
	hub, err := chromerelay.New(chromerelay.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Close() })
	return hub
}

func connectedRelay(t *testing.T) (*chromerelay.Hub, *fakeRelayPage) {
	t.Helper()
	hub := relayHub(t)
	p, err := hub.StartPairing(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := pairRelay(p)
	if err != nil {
		t.Fatal(err)
	}
	page := &fakeRelayPage{}
	ws, err := page.connect(p.Port, credential)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	for i := 0; !hub.Status().Connected; i++ {
		if i > 300 {
			t.Fatal("the extension did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return hub, page
}

func TestBrowserRelayConfirmsWhatThePageSays(t *testing.T) {
	hub, page := connectedRelay(t)
	ui := &fakeUI{answer: func(ConfirmRequest) bool { return true }}
	s := toolServer(t, ui)
	s.RegisterBrowserRelayTools(hub)
	_, studio, worker := s.SessionServersForKind("s1", "main")
	cs := connectMCPServer(t, studio)
	if listServerToolNames(t, worker)["browser_relay_act"] {
		t.Error("background workers got the browser")
	}
	act := func(args map[string]any) (string, bool) { return call(t, cs, "browser_relay_act", args) }

	if text, isErr := act(map[string]any{"method": "open", "url": "https://mail.example/"}); isErr || !strings.Contains(text, "11") {
		t.Fatalf("open: %s", text)
	}
	click := map[string]any{"method": "click", "tab_id": 11, "ref": "r1"}
	page.show(chromerelay.Target{URL: "https://mail.example/", Role: "link", Name: "Inbox"})
	if text, isErr := act(click); isErr || len(ui.asked) != 0 {
		t.Fatalf("a plain click asked %d times: %s", len(ui.asked), text)
	}

	page.show(chromerelay.Target{URL: "https://mail.example/", Role: "button", Name: "Send", Submits: true})
	if text, isErr := act(click); isErr || len(ui.asked) != 1 || page.count("click") != 2 {
		t.Fatalf("submit: %s, asked %d", text, len(ui.asked))
	}
	if items := strings.Join(ui.asked[0].Items, "\n"); !strings.Contains(items, "Send") || !strings.Contains(items, "mail.example") {
		t.Errorf("the card does not say what happens: %q", items)
	}

	ui.answer = func(ConfirmRequest) bool { return false }
	if text, isErr := act(click); isErr || text != "rejected by user" || page.count("click") != 2 {
		t.Errorf("rejection: %v %s", isErr, text)
	}
	ui.answer = func(ConfirmRequest) bool {
		page.show(chromerelay.Target{URL: "https://mail.example/", Role: "button", Name: "Delete all", Submits: true})
		return true
	}
	if text, isErr := act(click); !isErr || page.count("click") != 2 {
		t.Errorf("clicked a button that was swapped during the confirmation: %s", text)
	}

	text, isErr := act(map[string]any{"method": "screenshot", "tab_id": 11})
	if isErr {
		t.Fatal(text)
	}
	path, _ := decode(t, text)["screenshot_path"].(string)
	defer os.Remove(path)
	if data, err := os.ReadFile(path); err != nil || string(data) != "jpeg" {
		t.Errorf("screenshot file %q: %q %v", path, data, err)
	}

	// Another session has no say over this tab.
	_, studio2, _ := s.SessionServersForKind("s2", "main")
	if text, isErr := call(t, connectMCPServer(t, studio2), "browser_relay_act", map[string]any{"method": "snapshot", "tab_id": 11}); !isErr {
		t.Errorf("s2 read a tab of s1: %s", text)
	}
}

func TestBrowserRelayUploadAsksOnceWithTheFile(t *testing.T) {
	hub, page := connectedRelay(t)
	page.show(chromerelay.Target{URL: "https://jobs.example/apply", Role: "file"})
	ui := &fakeUI{answer: func(ConfirmRequest) bool { return true }}
	s := toolServer(t, ui)
	s.RegisterBrowserRelayTools(hub)
	cs := scopedClient(t, s.StudioMCP(), Invocation{SessionID: "s1"})
	call(t, cs, "browser_relay_act", map[string]any{"method": "open", "url": "https://jobs.example/apply"})

	file := filepath.Join(t.TempDir(), "cv.pdf")
	if err := os.WriteFile(file, []byte("cv"), 0o600); err != nil {
		t.Fatal(err)
	}
	text, isErr := call(t, cs, "browser_relay_act", map[string]any{"method": "upload", "tab_id": 11, "ref": "r1", "path": file})
	if isErr || len(ui.asked) != 1 || page.count("upload") != 1 {
		t.Fatalf("%s, asked %d, uploaded %d", text, len(ui.asked), page.count("upload"))
	}
	if !strings.Contains(strings.Join(ui.asked[0].Items, "\n"), "cv.pdf") {
		t.Errorf("the card does not name the file: %v", ui.asked[0].Items)
	}
}

func TestBrowserRelayWithoutInterfaceRefusesRiskyActions(t *testing.T) {
	hub, page := connectedRelay(t)
	page.show(chromerelay.Target{URL: "https://www.paypal.com/", Role: "link", Name: "Home"})
	s := toolServer(t, nil)
	s.RegisterBrowserRelayTools(hub)
	cs := scopedClient(t, s.StudioMCP(), Invocation{SessionID: "s1"})
	call(t, cs, "browser_relay_act", map[string]any{"method": "open", "url": "https://www.paypal.com/"})
	if text, isErr := call(t, cs, "browser_relay_act", map[string]any{"method": "click", "tab_id": 11, "ref": "r1"}); !isErr || page.count("click") != 0 {
		t.Errorf("clicked on a payment page unasked: %s", text)
	}
	if _, isErr := call(t, cs, "browser_relay_status", map[string]any{"action": "pair"}); !isErr {
		t.Error("pairing without anyone to show the code to")
	}
}

func TestBrowserRelayPairingShowsTheCodeToTheUserOnly(t *testing.T) {
	hub := relayHub(t)
	page := &fakeRelayPage{}
	var code string
	ui := &fakeUI{}
	ui.answer = func(r ConfirmRequest) bool {
		// The user reads the card and types it into the extension.
		p := chromerelay.Pairing{Port: hub.Status().Port}
		_, p.Code, _ = strings.Cut(r.Items[1], "：")
		code = p.Code
		credential, err := pairRelay(p)
		if err != nil {
			t.Error(err)
			return false
		}
		ws, err := page.connect(p.Port, credential)
		if err != nil {
			t.Error(err)
			return false
		}
		t.Cleanup(func() { _ = ws.Close() })
		return true
	}
	s := toolServer(t, ui)
	s.RegisterBrowserRelayTools(hub)
	cs := scopedClient(t, s.StudioMCP(), Invocation{SessionID: "s1"})
	text, isErr := call(t, cs, "browser_relay_status", map[string]any{"action": "pair"})
	if st := decode(t, text); isErr || st["connected"] != true || st["extension_id"] != relayExtensionID {
		t.Fatalf("%s", text)
	}
	if len(code) != 6 || strings.Contains(text, code) {
		t.Errorf("the code %q is in the result %s", code, text)
	}
	if text, isErr = call(t, cs, "browser_relay_status", map[string]any{"action": "revoke"}); isErr || decode(t, text)["paired"] != false {
		t.Errorf("revoke: %s", text)
	}
}

func TestBrowserRelayRefusesRemoteCallers(t *testing.T) {
	hub, page := connectedRelay(t)
	s := toolServer(t, &fakeUI{answer: func(ConfirmRequest) bool { return true }})
	s.RegisterBrowserRelayTools(hub)
	open := browserRelayActInput{Method: "open", URL: "https://example.com/"}
	for name, ctx := range map[string]context.Context{
		"IM":        imbridge.WithRemoteOrigin(context.Background(), "telegram"),
		"A2A":       WithInvocation(context.Background(), Invocation{SessionID: "s1", Principal: "a2a:peer"}),
		"bg worker": withBGWorker(context.Background()),
	} {
		if res, _, _ := s.browserRelayAct(ctx, hub, open); res == nil || !res.IsError {
			t.Errorf("%s: act allowed", name)
		}
		if res, _, _ := s.browserRelayStatus(ctx, hub, browserRelayStatusInput{Action: "revoke"}); res == nil || !res.IsError {
			t.Errorf("%s: status allowed", name)
		}
		if res, _, _ := s.browserRelayExport(ctx, hub, browserRelayExportInput{DestDir: filepath.Join(t.TempDir(), "x")}); res == nil || !res.IsError {
			t.Errorf("%s: export allowed", name)
		}
	}
	if page.count("open") != 0 || !hub.Status().Paired {
		t.Error("a refused call had an effect")
	}
}

// ---------- desktop computer use ----------
//
// computeruse_tools_test.go covers approvals and isolation; these cover the
// blocklist, receipts and diffs.

func TestDesktopToolsNeverTouchCredentialApps(t *testing.T) {
	ui := &fakeUI{answer: func(ConfirmRequest) bool { return true }}
	s := toolServer(t, ui)
	drv := &fakeComputerUseDriver{}
	s.SetComputerUseDriver(drv)
	ctx := WithInvocation(context.Background(), Invocation{SessionID: "s1"})
	for _, app := range []string{"1Password", "com.bitwarden.desktop", "Keychain Access.app", "Passwords", "System Settings", "SecurityAgent"} {
		inspect, _, _ := s.desktopInspect(ctx, desktopInspectInput{App: app})
		act, _, _ := s.desktopAct(ctx, DesktopActRequest{App: app, Action: "type_text", Text: "x"})
		shot, _, _ := s.desktopScreenshot(ctx, desktopScreenshotInput{App: app})
		if !inspect.IsError || !act.IsError || !shot.IsError {
			t.Errorf("%s: inspect, act, screenshot refused = %v %v %v", app, inspect.IsError, act.IsError, shot.IsError)
		}
	}
	if len(drv.inspects)+len(drv.acts)+len(drv.screenshots)+len(ui.asked) != 0 {
		t.Error("a blocked app reached the driver, or the user was asked to allow it")
	}
}

// scriptedDriver serves a changing tree and fixed receipts.
type scriptedDriver struct {
	fakeComputerUseDriver
	result DesktopInspectResult
	act    DesktopActResult
}

func (d *scriptedDriver) Inspect(context.Context, string, int) (DesktopInspectResult, error) {
	return d.result, nil
}
func (d *scriptedDriver) Act(context.Context, DesktopActRequest) (DesktopActResult, error) {
	return d.act, nil
}

func TestDesktopInspectDiffIsPerSession(t *testing.T) {
	s := toolServer(t, &fakeUI{})
	button := func(ref, value string) DesktopAXElement {
		return DesktopAXElement{Ref: ref, Role: "AXButton", Value: value, Enabled: true}
	}
	drv := &scriptedDriver{result: DesktopInspectResult{PID: 7, AppName: "Notes",
		Elements: []DesktopAXElement{button("e1", ""), button("e2", ""), button("e3", ""), button("e4", "")}}}
	s.SetComputerUseDriver(drv)
	inspect := func(session string, full bool) DesktopInspectResult {
		t.Helper()
		ctx := WithInvocation(context.Background(), Invocation{SessionID: session})
		res, _, _ := s.desktopInspect(ctx, desktopInspectInput{App: "Notes", Diff: true, Full: full})
		got, ok := res.StructuredContent.(DesktopInspectResult)
		if !ok || got.Diff == nil {
			t.Fatalf("%+v", res)
		}
		return got
	}

	first := inspect("s1", false)
	if !first.Diff.Full || len(first.Elements) != 4 || first.SnapshotID == "" {
		t.Fatalf("first inspect %+v", first)
	}
	drv.result.Elements = []DesktopAXElement{button("e1", "on"), button("e2", ""), button("e3", ""), button("e4", "")}
	second := inspect("s1", false)
	if d := second.Diff; d.Full || d.BaseSnapshotID != first.SnapshotID || len(d.Changed) != 1 || d.Changed[0].Value != "on" ||
		d.UnchangedCount != 3 || len(second.Elements) != 0 {
		t.Errorf("second inspect %+v", second)
	}
	if other := inspect("s2", false); !other.Diff.Full {
		t.Error("s2 got a diff against a tree only s1 has seen")
	}
	if forced := inspect("s1", true); !forced.Diff.Full || len(forced.Elements) != 4 {
		t.Errorf("forced %+v", forced)
	}
	drv.result.PID = 8
	if restarted := inspect("s1", false); !restarted.Diff.Full {
		t.Error("a restarted app was diffed against its old process")
	}
}

func TestDesktopActReportsDelivery(t *testing.T) {
	s := toolServer(t, &fakeUI{answer: func(ConfirmRequest) bool { return true }})
	drv := &scriptedDriver{}
	s.SetComputerUseDriver(drv)
	ctx := WithInvocation(context.Background(), Invocation{SessionID: "s1"})
	for _, c := range []struct {
		act  DesktopActResult
		want string
	}{
		{DesktopActResult{Delivery: "verified"}, "verified"},
		{DesktopActResult{Note: "suppressed: no menu item has the shortcut"}, "suppressed"},
		{DesktopActResult{Note: "failed: the focused field did not change"}, "failed"},
		{DesktopActResult{Note: "AXPress e1 on Notes"}, "unverified"},
		{DesktopActResult{}, "unverified"},
	} {
		drv.act = c.act
		res, _, _ := s.desktopAct(ctx, DesktopActRequest{App: "Notes", Action: "key_combo", Key: "s"})
		if got, _ := res.StructuredContent.(DesktopActResult); got.Delivery != c.want {
			t.Errorf("%+v reported as %q, want %q", c.act, got.Delivery, c.want)
		}
	}
}
