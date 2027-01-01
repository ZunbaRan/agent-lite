package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/imbridge"
	"agentlite/internal/store"
)

type fakeComputerUseDriver struct {
	mu          sync.Mutex
	inspects    []string
	lastDepth   int
	acts        []DesktopActRequest
	screenshots []string
}

func (f *fakeComputerUseDriver) Inspect(_ context.Context, app string, maxDepth int) (DesktopInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inspects = append(f.inspects, app)
	f.lastDepth = maxDepth
	return DesktopInspectResult{
		PID:         4321,
		BundleID:    "com.apple.Notes",
		AppName:     app,
		WindowTitle: "All iCloud",
		WindowRect:  [4]int{80, 60, 960, 680},
		Elements: []DesktopAXElement{
			{
				Ref:     "ax-btn-new",
				Role:    "AXButton",
				Title:   "New Note",
				Enabled: true,
				Bounds:  [4]int{120, 74, 28, 28},
				Actions: []string{"AXPress"},
			},
		},
	}, nil
}

func (f *fakeComputerUseDriver) Act(_ context.Context, req DesktopActRequest) (DesktopActResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acts = append(f.acts, req)
	return DesktopActResult{
		FocusPreserved: true,
		Note:           "executed " + req.Action + " without focus steal",
	}, nil
}

func (f *fakeComputerUseDriver) Screenshot(_ context.Context, app string) (string, int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.screenshots = append(f.screenshots, app)
	return "/tmp/cu_window_1280.png", 1280, 906, nil
}

func TestComputerUseTools_ZeroFocusConfirmCacheAndRemoteWorkerIsolation(t *testing.T) {
	base := t.TempDir()
	stDir, err := store.Open(filepath.Join(base, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := apps.Open(stDir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	ui := &fakeUI{}
	s := New(d, capability.New(), ui)
	drv := &fakeComputerUseDriver{}
	s.SetComputerUseDriver(drv)

	// 1. Server exposure: present on MCP & StudioMCP, NEVER on CoreMCP or WorkerMCP.
	coreTools := listServerToolNames(t, s.CoreMCP())
	studioTools := listServerToolNames(t, s.StudioMCP())
	workerTools := listServerToolNames(t, s.WorkerMCP())
	for _, name := range []string{"desktop_inspect", "desktop_act", "desktop_screenshot"} {
		if !studioTools[name] {
			t.Fatalf("StudioMCP must expose %s", name)
		}
		if coreTools[name] {
			t.Fatalf("CoreMCP must NOT expose %s (preserve lean CoreMCP budget)", name)
		}
		if workerTools[name] {
			t.Fatalf("WorkerMCP must NEVER expose %s", name)
		}
	}

	// Direct bgworker context calls must also fail closed on all 3 handlers.
	bgCtx := withBGWorker(context.Background())
	if res, _, _ := s.desktopInspect(bgCtx, desktopInspectInput{App: "Notes"}); res == nil || !res.IsError {
		t.Fatalf("expected desktop_inspect blocked in bgworker context")
	}
	if res, _, _ := s.desktopAct(bgCtx, DesktopActRequest{App: "Notes", Action: "ax_press", Ref: "ax-1"}); res == nil || !res.IsError {
		t.Fatalf("expected desktop_act blocked in bgworker context")
	}
	if res, _, _ := s.desktopScreenshot(bgCtx, desktopScreenshotInput{App: "Notes"}); res == nil || !res.IsError {
		t.Fatalf("expected desktop_screenshot blocked in bgworker context")
	}

	// 2. Session-scoped Studio servers verify per-(session, targetApp) confirm caching.
	_, sessAStudio, _ := s.SessionServersForKind("sess-A", "main")
	_, sessBStudio, _ := s.SessionServersForKind("sess-B", "workbench")
	csA := connectMCPServer(t, sessAStudio)
	csB := connectMCPServer(t, sessBStudio)

	// Inspect & Screenshot run cleanly without popping Confirm.
	inspTxt, isErr := call(t, csA, "desktop_inspect", map[string]any{"app": "Notes", "max_depth": 99})
	if isErr {
		t.Fatalf("desktop_inspect failed: %s", inspTxt)
	}
	var inspRes DesktopInspectResult
	if err := json.Unmarshal([]byte(inspTxt), &inspRes); err != nil || inspRes.BundleID != "com.apple.Notes" || len(inspRes.Elements) != 1 || drv.lastDepth != 12 {
		t.Fatalf("unexpected inspect result: %+v depth=%d err=%v", inspRes, drv.lastDepth, err)
	}
	shotTxt, isErr := call(t, csA, "desktop_screenshot", map[string]any{"app": "Notes"})
	if isErr || !strings.Contains(shotTxt, "1280") {
		t.Fatalf("desktop_screenshot failed: isErr=%v txt=%q", isErr, shotTxt)
	}
	if len(ui.asked) != 0 {
		t.Fatalf("inspect/screenshot must not ask confirm, got %d prompts", len(ui.asked))
	}

	// Invalid desktop_act inputs fail fast before prompting Confirm.
	if _, bad := call(t, csA, "desktop_act", map[string]any{"app": "Notes", "action": "ax_press"}); !bad || len(ui.asked) != 0 {
		t.Fatalf("missing ref should fail before confirm")
	}

	// User rejects first desktop_act -> driver.Act is NOT called and rejection is NOT cached as approved.
	ui.answer = func(ConfirmRequest) bool { return false }
	actTxt, isErr := call(t, csA, "desktop_act", map[string]any{
		"app":    "Notes",
		"action": "ax_press",
		"ref":    "ax-btn-new",
	})
	if isErr || actTxt != "rejected by user" || len(drv.acts) != 0 {
		t.Fatalf("expected clean rejection without execution, got isErr=%v txt=%q acts=%d", isErr, actTxt, len(drv.acts))
	}
	if len(ui.asked) != 1 || !strings.Contains(ui.asked[0].Title, "允许 Agent 在后台操作应用「Notes」（零抢焦点模式）？") {
		t.Fatalf("unexpected Confirm title: %+v", ui.asked)
	}

	// User approves desktop_act on "Notes" in sess-A -> executes and caches for normalized ("sess-A", "notes").
	ui.answer = func(ConfirmRequest) bool { return true }
	actTxt, isErr = call(t, csA, "desktop_act", map[string]any{
		"app":    "Notes",
		"action": "ax_press",
		"ref":    "ax-btn-new",
	})
	if isErr || len(drv.acts) != 1 || len(ui.asked) != 2 {
		t.Fatalf("expected confirmed execution, got isErr=%v txt=%q acts=%d asks=%d", isErr, actTxt, len(drv.acts), len(ui.asked))
	}
	var actRes DesktopActResult
	if err := json.Unmarshal([]byte(actTxt), &actRes); err != nil || !actRes.FocusPreserved {
		t.Fatalf("expected FocusPreserved=true, got %+v err=%v", actRes, err)
	}

	// Subsequent desktop_act in sess-A on normalized variants (" notes ", "Notes.app") must NOT re-prompt!
	for _, alias := range []string{" notes ", "Notes.app"} {
		_, isErr = call(t, csA, "desktop_act", map[string]any{
			"app":    alias,
			"action": "type_text",
			"text":   "Zero focus steal",
		})
		if isErr {
			t.Fatalf("cached desktop_act(%q) failed", alias)
		}
	}
	if len(ui.asked) != 2 || len(drv.acts) != 3 {
		t.Fatalf("expected cached approval (asks=2, acts=3), got asks=%d acts=%d", len(ui.asked), len(drv.acts))
	}

	// Different app in sess-A ("com.apple.Safari") MUST trigger a new Confirm prompt.
	_, isErr = call(t, csA, "desktop_act", map[string]any{
		"app":       "com.apple.Safari",
		"action":    "key_combo",
		"key":       "l",
		"modifiers": []string{"cmd"},
	})
	if isErr || len(ui.asked) != 3 {
		t.Fatalf("different target app must ask confirm, got isErr=%v asks=%d", isErr, len(ui.asked))
	}

	// Same app ("Notes") in a DIFFERENT session (sess-B) MUST trigger its own Confirm prompt.
	_, isErr = call(t, csB, "desktop_act", map[string]any{
		"app":        "Notes",
		"action":     "scroll",
		"delta_y":    -240,
		"coord_space": "window",
	})
	if isErr || len(ui.asked) != 4 {
		t.Fatalf("different session must not inherit sess-A approval, got isErr=%v asks=%d", isErr, len(ui.asked))
	}

	// 3. Headless server (UI == nil) fails closed on desktop_act.
	headless := New(d, capability.New(), nil)
	headless.SetComputerUseDriver(drv)
	headlessCS := connectMCPServer(t, headless.StudioMCP())
	if hTxt, hErr := call(t, headlessCS, "desktop_act", map[string]any{"app": "Notes", "action": "ax_press", "ref": "ax-btn-new"}); !hErr || !strings.Contains(hTxt, "confirmation") {
		t.Fatalf("headless desktop_act must fail closed, got hErr=%v hTxt=%q", hErr, hTxt)
	}

	// 4. Remote IM contexts (imbridge.WithRemoteOrigin & Invocation.RemoteOrigin/Principal) are strictly blocked!
	for _, ch := range []string{"feishu", "telegram"} {
		imCtx := imbridge.WithRemoteOrigin(context.Background(), ch)
		if res, _, _ := s.desktopInspect(imCtx, desktopInspectInput{App: "Notes"}); res == nil || !res.IsError {
			t.Fatalf("imbridge(%s) desktop_inspect must be blocked", ch)
		}
		if res, _, _ := s.desktopAct(imCtx, DesktopActRequest{App: "Notes", Action: "ax_press", Ref: "ax-btn-new"}); res == nil || !res.IsError {
			t.Fatalf("imbridge(%s) desktop_act must be blocked", ch)
		}
		if res, _, _ := s.desktopScreenshot(imCtx, desktopScreenshotInput{App: "Notes"}); res == nil || !res.IsError {
			t.Fatalf("imbridge(%s) desktop_screenshot must be blocked", ch)
		}

		remoteCS := scopedClient(t, s.StudioMCP(), Invocation{SessionID: "sess-A", Principal: ch, RemoteOrigin: ch})
		for _, toolName := range []string{"desktop_inspect", "desktop_act", "desktop_screenshot"} {
			args := map[string]any{"app": "Notes"}
			if toolName == "desktop_act" {
				args["action"] = "ax_press"
				args["ref"] = "ax-btn-new"
			}
			rTxt, rErr := call(t, remoteCS, toolName, args)
			if !rErr || !strings.Contains(strings.ToLower(rTxt), "remote") {
				t.Fatalf("remote %s %s must be blocked even for pre-approved sess-A, got rErr=%v rTxt=%q", ch, toolName, rErr, rTxt)
			}
		}
	}
}

func TestDesktopGuideAction_ZeroConfirmRefResolutionAndIsolation(t *testing.T) {
	base := t.TempDir()
	stDir, err := store.Open(filepath.Join(base, "data"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := apps.Open(stDir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	ui := &fakeUI{answer: func(ConfirmRequest) bool { return false }}
	s := New(d, capability.New(), ui)
	drv := &fakeComputerUseDriver{}
	s.SetComputerUseDriver(drv)

	var gotGuides []DesktopGuideRequest
	s.SetDesktopGuideHandler(func(_ context.Context, req DesktopGuideRequest) error {
		gotGuides = append(gotGuides, req)
		return nil
	})

	_, sessStudio, _ := s.SessionServersForKind("sess-guide", "main")
	cs := connectMCPServer(t, sessStudio)

	// 1. Inspect first so ref "ax-btn-new" bounds [120, 74, 28, 28] are cached for this session.
	if txt, isErr := call(t, cs, "desktop_inspect", map[string]any{"app": "Notes"}); isErr {
		t.Fatalf("desktop_inspect failed: %s", txt)
	}

	// 2. Calling desktop_act(action:"desktop_guide", ref:"ax-btn-new") resolves bounds from
	//    the session snapshot, invokes the visual guide handler, and NEVER prompts confirmation
	//    or runs mutating driver actions!
	outTxt, isErr := call(t, cs, "desktop_act", map[string]any{
		"app":    "Notes",
		"action": "desktop_guide",
		"ref":    "ax-btn-new",
		"hint":   "点这里新建笔记",
	})
	if isErr {
		t.Fatalf("desktop_guide failed: %s", outTxt)
	}
	if len(ui.asked) != 0 {
		t.Fatalf("desktop_guide must not require destructive confirmation, got %d prompts", len(ui.asked))
	}
	if len(drv.acts) != 0 {
		t.Fatalf("desktop_guide must not click/mutate app via driver.Act, got %d acts", len(drv.acts))
	}
	if len(gotGuides) != 1 {
		t.Fatalf("expected 1 guide invocation, got %d", len(gotGuides))
	}
	g := gotGuides[0]
	if g.X != 120 || g.Y != 74 || g.W != 28 || g.H != 28 || g.Label != "New Note" || g.Hint != "点这里新建笔记" {
		t.Fatalf("unexpected resolved guide request: %+v", g)
	}

	// 2b. Expired or unknown ref without explicit (x, y, w, h) MUST fail cleanly
	//     asking the agent to re-run desktop_inspect, and MUST NOT draw at (0, 0).
	errTxt, isErr := call(t, cs, "desktop_act", map[string]any{
		"app":    "Notes",
		"action": "desktop_guide",
		"ref":    "ax-expired-999",
		"hint":   "点这里",
	})
	if !isErr || !strings.Contains(errTxt, "desktop_inspect") {
		t.Fatalf("expected expired desktop_guide ref to fail with desktop_inspect guidance, got isErr=%v txt=%q", isErr, errTxt)
	}
	if len(gotGuides) != 1 {
		t.Fatalf("expired ref must NOT invoke desktop guide handler; got %d invocations (%+v)", len(gotGuides), gotGuides)
	}
	if len(drv.acts) != 0 {
		t.Fatalf("expired ref must NOT invoke driver.Act; got %d acts", len(drv.acts))
	}

	// Ref from a different session must also fail cleanly without invoking guide handler.
	_, otherStudio, _ := s.SessionServersForKind("sess-other-guide", "main")
	otherCS := connectMCPServer(t, otherStudio)
	if otherErrTxt, otherBad := call(t, otherCS, "desktop_act", map[string]any{
		"app":    "Notes",
		"action": "desktop_guide",
		"ref":    "ax-btn-new",
	}); !otherBad || !strings.Contains(otherErrTxt, "desktop_inspect") {
		t.Fatalf("expected cross-session ref to fail cleanly, got bad=%v txt=%q", otherBad, otherErrTxt)
	}
	if len(gotGuides) != 1 {
		t.Fatalf("cross-session ref must NOT invoke desktop guide handler; got %d", len(gotGuides))
	}

	// 3. Forbidden password managers remain strictly refused even for desktop_guide.
	if txt, bad := call(t, cs, "desktop_act", map[string]any{
		"app": "1Password", "action": "desktop_guide", "x": 100, "y": 100, "w": 80, "h": 32,
	}); !bad || !strings.Contains(txt, "password manager") {
		t.Fatalf("expected 1Password refused for desktop_guide, got bad=%v txt=%q", bad, txt)
	}

	// 4. Remote IM channels and background workers remain blocked.
	remoteCS := scopedClient(t, s.StudioMCP(), Invocation{SessionID: "sess-guide", Principal: "feishu", RemoteOrigin: "feishu"})
	if txt, bad := call(t, remoteCS, "desktop_act", map[string]any{
		"app": "Notes", "action": "desktop_guide", "x": 100, "y": 100, "w": 80, "h": 32,
	}); !bad || !strings.Contains(strings.ToLower(txt), "remote") {
		t.Fatalf("expected remote desktop_guide blocked, got bad=%v txt=%q", bad, txt)
	}
}
