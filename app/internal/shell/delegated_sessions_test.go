package shell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/mcpserver"
	"agentlite/internal/plugin"
)

func TestDelegatedChildSessionLifecycleTreeGuardsAndSupervise(t *testing.T) {
	e := newEnv(t)
	e.s.ShowConsole("test")

	var mu sync.Mutex
	var promptsBySess = map[string][]string{}
	e.s.backendFactory = func(sessID, sDir, sBGDir string) (agent.Backend, error) {
		fb := agent.NewFake()
		fb.Reply = func(prompt string) []agent.Event {
			mu.Lock()
			promptsBySess[sessID] = append(promptsBySess[sessID], prompt)
			mu.Unlock()
			return []agent.Event{{Kind: agent.TextDelta, Text: "子会话已完成：" + sessID}}
		}
		return fb, nil
	}
	e.fake.Reply = func(prompt string) []agent.Event {
		mu.Lock()
		promptsBySess[mainSessionID] = append(promptsBySess[mainSessionID], prompt)
		mu.Unlock()
		return []agent.Event{{Kind: agent.TextDelta, Text: "父会话已收到监督回调。"}}
	}

	ctx := context.Background()
	pumpDone := make(chan struct{})
	go func() {
		for {
			select {
			case <-pumpDone:
				return
			default:
				e.s.runOnUI(func() { e.s.runQueued() })
				time.Sleep(5 * time.Millisecond)
			}
		}
	}()
	defer close(pumpDone)

	// 0. Non-main side chats MUST be blocked from spawning parent-child threads,
	// whereas Main Chief Agent ("main") IS unlocked as the cross-mode super-coordinator!
	var sideID string
	e.s.runOnUI(func() {
		e.s.startSideChat("普通旁聊", "")
		sideID = e.s.sess.activeID
	})
	if blocked, _ := e.s.CheckDelegationPolicyForSession(sideID, "chat_session", map[string]any{"action": "create"}); !blocked {
		t.Fatalf("expected non-main side chat to be blocked from spawning parent-child threads")
	}
	if _, err := e.s.CreateDelegatedChatSession(ctx, mcpserver.CreateChatSessionRequest{
		CallerSessionID: sideID,
		Title:           "不应允许的旁聊子会话",
		Prompt:          "test",
	}); err == nil {
		t.Fatalf("expected CreateDelegatedChatSession to fail for non-main side chat")
	}
	if blocked, reason := e.s.CheckDelegationPolicyForSession(mainSessionID, "chat_session", map[string]any{"action": "create"}); blocked {
		t.Fatalf("expected main chief agent unlocked to spawn child threads, got blocked: %s", reason)
	}
	mainChild, err := e.s.CreateDelegatedChatSession(ctx, mcpserver.CreateChatSessionRequest{
		CallerSessionID: mainSessionID,
		Title:           "主Agent派生的工作台子线程",
		Prompt:          "从主聊天跨模式创建子会话",
		CallbackMode:    "none",
	})
	if err != nil || mainChild.ParentID != mainSessionID || mainChild.Kind != "workbench" {
		t.Fatalf("expected main chief CreateDelegatedChatSession to succeed: info=%+v err=%v", mainChild, err)
	}
	if waitMain, err := e.s.WaitChatSessions(ctx, []string{mainChild.SessionID}, 2*time.Second, "all"); err != nil || waitMain.TimedOut {
		t.Fatalf("WaitChatSessions(mainChild) failed: res=%+v err=%v", waitMain, err)
	}

	// 1. Start a Workbench (workspace) session and spawn an independent child session under it.
	var wb SessionRecord
	e.s.runOnUI(func() {
		wb = e.s.StartWorkbenchSession("架构排查工作台")
	})
	if blocked, reason := e.s.CheckDelegationPolicyForSession(wb.ID, "chat_session", map[string]any{"action": "create"}); blocked {
		t.Fatalf("expected workbench session allowed to spawn child thread, blocked: %s", reason)
	}
	info, err := e.s.CreateDelegatedChatSession(ctx, mcpserver.CreateChatSessionRequest{
		CallerSessionID: wb.ID,
		Title:           "演示：独立子会话",
		Prompt:          "帮我检查目录状态并汇报结果",
		Kind:            "workbench",
		CallbackMode:    "supervise",
	})
	if err != nil {
		t.Fatalf("CreateDelegatedChatSession: %v", err)
	}
	if info.ParentID != wb.ID || info.RelationKind != "delegated" || info.Kind != "workbench" {
		t.Fatalf("expected delegated workbench child under %s, got %+v", wb.ID, info)
	}

	// Wait directly for automatic [监督回调] delivery to parent workbench session.
	deadline := time.Now().Add(3 * time.Second)
	gotSupervise := false
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, p := range promptsBySess[wb.ID] {
			if strings.Contains(p, "[监督回调]") && strings.Contains(p, info.SessionID) {
				gotSupervise = true
				break
			}
		}
		mu.Unlock()
		if gotSupervise {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !gotSupervise {
		t.Fatalf("expected [监督回调] wakeup delivered to parent workbench session, got %+v", promptsBySess[wb.ID])
	}

	// Verify child received <delegated_source> metadata referencing parent workbench.
	mu.Lock()
	childPrompts := append([]string(nil), promptsBySess[info.SessionID]...)
	mu.Unlock()
	if len(childPrompts) == 0 || !strings.Contains(childPrompts[0], "parent_session_id: "+wb.ID) {
		t.Fatalf("expected <delegated_source> header in child wire prompt, got %+v", childPrompts)
	}

	// Explicit WaitChatSessions immediately sees the ready child cleanly.
	waitRes, err := e.s.WaitChatSessions(ctx, []string{info.SessionID}, 3*time.Second, "all")
	if err != nil || waitRes.TimedOut || len(waitRes.Sessions) != 1 || waitRes.Sessions[0].State != "ready" {
		t.Fatalf("WaitChatSessions failed: res=%+v err=%v", waitRes, err)
	}

	// 2. Child must NOT appear duplicated in top-level workbenchSessions() or regularSideSessions(), and MUST render nested in sidebar tree.
	for _, r := range e.s.workbenchSessions() {
		if r.ID == info.SessionID {
			t.Fatalf("delegated child %s must not duplicate in top-level workbenchSessions", r.ID)
		}
	}
	for _, r := range e.s.regularSideSessions() {
		if r.ID == info.SessionID {
			t.Fatalf("delegated child %s must not duplicate in top-level regularSideSessions", r.ID)
		}
	}
	ct := ui.NewTester(e.s.ConsoleView, 1180, 760)
	settle(ct)
	if !ct.HasText("演示：独立子会话") {
		t.Fatalf("expected delegated child rendered in Console sidebar tree, texts=%v", ct.Texts())
	}

	// 3. Clicking into child session opens its full conversation and shows parent breadcrumb.
	e.s.switchSession(info.SessionID)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "独立子会话") || !strings.Contains(joined, "架构排查工作台") {
		t.Fatalf("expected parent breadcrumb + child badge in child session header, got: %s", joined)
	}

	// 4. Follow-up message preserves child history cleanly.
	sendRes, err := e.s.SendMessageToChatSession(ctx, mcpserver.SendChatSessionMessageRequest{
		CallerSessionID: wb.ID,
		SessionID:       info.SessionID,
		Prompt:          "再追加一条核对结论",
		CallbackMode:    "none",
	})
	if err != nil || sendRes.SessionID != info.SessionID {
		t.Fatalf("SendMessageToChatSession: res=%+v err=%v", sendRes, err)
	}
	_, _ = e.s.WaitChatSessions(ctx, []string{info.SessionID}, 3*time.Second, "all")
	readRes, err := e.s.ReadChatSession(ctx, info.SessionID, 20)
	if err != nil || len(readRes.Messages) < 3 {
		t.Fatalf("expected preserved multi-turn history in child session, got %+v err=%v", readRes, err)
	}

	// 5. Nested Delegation Guard: disabled by default -> child cannot spawn grandchild.
	if blocked, _ := e.s.CheckDelegationPolicyForSession(info.SessionID, "create_chat_session", map[string]any{}); !blocked {
		t.Fatalf("expected nested delegation blocked by default")
	}
	// Enable NestedDelegation -> allowed!
	e.s.settings.update(func(x *Settings) { x.NestedDelegation = true })
	if blocked, reason := e.s.CheckDelegationPolicyForSession(info.SessionID, "create_chat_session", map[string]any{}); blocked {
		t.Fatalf("expected nested delegation allowed when enabled, blocked: %s", reason)
	}

	// 6. Sibling Isolation Guard: child A cannot message child B directly.
	infoB, err := e.s.CreateDelegatedChatSession(ctx, mcpserver.CreateChatSessionRequest{
		CallerSessionID: wb.ID,
		Title:           "兄弟子会话 B",
		Prompt:          "独立跑任务 B",
		CallbackMode:    "none",
	})
	if err != nil {
		t.Fatalf("create sibling B: %v", err)
	}
	if blocked, _ := e.s.CheckDelegationPolicyForSession(info.SessionID, "send_message_to_chat_session", map[string]any{"session_id": infoB.SessionID}); !blocked {
		t.Fatalf("expected sibling-to-sibling direct message to be blocked")
	}
	// Child A CAN report back to its own parent workbench session.
	if blocked, reason := e.s.CheckDelegationPolicyForSession(info.SessionID, "send_message_to_chat_session", map[string]any{"session_id": wb.ID}); blocked {
		t.Fatalf("expected child-to-parent message allowed, blocked: %s", reason)
	}
}

func TestBuiltinAppsBidirectionalBoardAndCustomAppExcluded(t *testing.T) {
	e := newEnv(t)

	// Register a synthetic user-created Custom App (!Builtin) on disk to verify it is excluded.
	plugDir := t.TempDir()
	crmDir := filepath.Join(plugDir, "custom-crm")
	if err := os.MkdirAll(crmDir, 0o700); err != nil {
		t.Fatalf("mkdir custom plugin: %v", err)
	}
	manifestJSON := `{"id":"custom-crm","name":"自定义 CRM","primary_view":"custom-crm:main","views":[{"id":"custom-crm:main","title":"CRM"}]}`
	if err := os.WriteFile(filepath.Join(crmDir, "manifest.json"), []byte(manifestJSON), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	e.s.plugins = plugin.NewRegistry(plugDir, e.s.reg)
	e.s.plugins.Reload()

	// 1. Opening 成果库 (builtin:artifacts) from Chat MUST show "放回看板" and dock into Board cViewResources!
	artFrag := e.s.openFragment("builtin:artifacts", nil, "user")
	sid, canDock := e.s.fragmentDockSurfaceID(artFrag)
	if !canDock || sid != "resources" {
		t.Fatalf("expected builtin:artifacts to dock into resources, got (%q, %v)", sid, canDock)
	}
	at := ui.NewTester(artFrag.view, 440, 560)
	settle(at)
	if !at.HasText("放回看板") && !at.HasText("Dock") {
		t.Fatalf("expected floating builtin:artifacts card to render 放回看板 button, texts=%v", at.Texts())
	}
	if err := e.s.DockFragmentToBoard(artFrag); err != nil {
		t.Fatalf("DockFragmentToBoard(builtin:artifacts): %v", err)
	}
	if e.s.console.view != cViewResources {
		t.Fatalf("expected Board view = %s after docking artifacts, got %s", cViewResources, e.s.console.view)
	}
	if e.s.frags.byID("builtin:artifacts") != nil {
		t.Fatalf("expected floating builtin:artifacts card closed after docking")
	}

	// 2. Built-in utility apps (e.g. todo:list, snippet:list, timer:list) dock into Board cViewBuiltinApp AND tear back out!
	for _, fragID := range []string{"todo:list", "snippet:list", "timer:list", "note:list", "reminder:list", "clip:history"} {
		f := e.s.openFragment(fragID, nil, "user")
		dsid, ok := e.s.fragmentDockSurfaceID(f)
		if !ok || dsid != "app:"+fragID {
			t.Fatalf("expected %s -> app:%s, got (%q, %v)", fragID, fragID, dsid, ok)
		}
		if err := e.s.DockFragmentToBoard(f); err != nil {
			t.Fatalf("DockFragmentToBoard(%s): %v", fragID, err)
		}
		if e.s.console.view != cViewBuiltinApp || e.s.console.activeBuiltinAppID != fragID {
			t.Fatalf("expected Board docked on cViewBuiltinApp/%s, got %s/%s", fragID, e.s.console.view, e.s.console.activeBuiltinAppID)
		}
		// Render inside Board and verify no noisy "拆出卡片" button clutters Board chrome.
		ct := ui.NewTester(e.s.ConsoleView, 1180, 760)
		settle(ct)
		if ct.HasText("拆出卡片") || ct.HasText("Tear out") {
			t.Fatalf("docked built-in app %s inside Board must not show 拆出卡片 button", fragID)
		}
		// Tear back out onto desktop -> opens floating card again!
		torn, err := e.s.TearOutSurface("app:" + fragID)
		if err != nil || torn == nil || torn.id != fragID {
			t.Fatalf("TearOutSurface(app:%s) failed: torn=%v err=%v", fragID, torn, err)
		}
		e.s.closeFragment(torn, "test")
	}

	// 3. Custom user app (!Builtin) MUST NOT participate in Board docking ("custom app 不参与").
	customFrag := &fragment{s: e.s, id: "custom-crm:main", inst: "custom-1"}
	if _, ok := e.s.fragmentDockSurfaceID(customFrag); ok {
		t.Fatalf("custom user app custom-crm:main must NOT dock into Board")
	}
	if !e.s.isCustomAppFragment("custom-crm:main") {
		t.Fatalf("expected isCustomAppFragment(custom-crm:main) = true")
	}
}
