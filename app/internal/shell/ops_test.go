package shell

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/bgmgr"
	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

func TestAttentionAggregationAndCount(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	bgStore, err := bgmgr.Open(t.TempDir(), bgmgr.WatchdogConfig{})
	if err != nil {
		t.Fatalf("bgmgr.Open: %v", err)
	}
	e.s.bgStore = bgStore

	if got := e.s.attentionCount(); got != 0 {
		t.Fatalf("expected 0 attention items initially, got %d", got)
	}

	// 1. Add pending confirm card in active session.
	cc := &confirmCard{
		req: mcpserver.ConfirmRequest{
			Title: "Delete production directory",
			Verb:  "Delete",
			Items: []string{"rm -rf ./dist"},
		},
		answer: make(chan bool, 1),
		state:  confirmPending,
	}
	e.s.addMsg(&message{role: roleCard, confirm: cc, done: true})

	// 2. Add pending A2A / approval inbox item.
	ib, err := e.data.Inbox.Add(apps.NewInboxItem{
		ExternalID: "attn-ibx-1",
		Kind:       apps.InboxA2A,
		Title:      "同事A请求同步 Q3 预算表",
		Body:       "请确认是否允许发送脱敏摘要",
		Source:     "LAN A2A · 同事A",
	})
	if err != nil {
		t.Fatalf("Inbox.Add: %v", err)
	}

	// 3. Add a watchdog-suspended background checkpoint.
	if err := bgStore.Register(bgmgr.Checkpoint{
		TaskID:          "bg-42",
		Title:           "夜间文档巡检",
		OriginSessionID: mainSessionID,
		Prompt:          "check docs",
		Status:          bgmgr.StatusRunning,
	}); err != nil {
		t.Fatalf("bgStore.Register: %v", err)
	}
	if _, err := bgStore.Suspend("bg-42", "stall", "连续 2 分钟无进展，是否继续？", ""); err != nil {
		t.Fatalf("bgStore.Suspend: %v", err)
	}

	// 4. Add unread background session (and verify active session is NOT counted even if Unread=true).
	e.s.sess.records[0].Unread = true // active main session should be ignored
	e.s.sess.records = append(e.s.sess.records, SessionRecord{
		ID:        "side-unread-1",
		Kind:      "side",
		Title:     "发布检查线程",
		Preview:   "已完成 12 项回归核验",
		Unread:    true,
		CreatedAt: *e.now,
		UpdatedAt: *e.now,
	})

	items := e.s.myAttentionItems()
	if len(items) != 4 {
		t.Fatalf("expected 4 attention items, got %d: %+v", len(items), items)
	}
	if e.s.attentionCount() != 4 || e.s.AttentionCount() != 4 {
		t.Fatalf("attentionCount mismatch: %d / %d", e.s.attentionCount(), e.s.AttentionCount())
	}

	// Verify strict priority order: confirm -> bg_task -> a2a_inbox -> unread_session.
	wantKinds := []string{"confirm", "bg_task", "a2a_inbox", "unread_session"}
	for i, want := range wantKinds {
		if items[i].Kind != want {
			t.Fatalf("item[%d].Kind = %q, want %q (all=%+v)", i, items[i].Kind, want, items)
		}
	}
	if items[0].Severity != "urgent" || items[1].Severity != "urgent" || items[2].InboxID != ib.ID || items[3].SessionID != "side-unread-1" {
		t.Fatalf("unexpected item metadata: %+v", items)
	}

	// Mark all read clears unread sessions and inbox unread flag, while keeping pending confirm + inbox + bg_task.
	e.s.markAllAttentionRead()
	if got := e.s.attentionCount(); got != 3 {
		t.Fatalf("expected 3 items after markAllAttentionRead (unread session cleared), got %d", got)
	}
	if e.data.Inbox.UnreadCount() != 0 {
		t.Fatalf("expected 0 unread inbox items after markAllAttentionRead, got %d", e.data.Inbox.UnreadCount())
	}
}

func TestAttentionConsoleViewAndActions(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.uiChinese = true
	bgStore, err := bgmgr.Open(t.TempDir(), bgmgr.WatchdogConfig{})
	if err != nil {
		t.Fatalf("bgmgr.Open: %v", err)
	}
	e.s.bgStore = bgStore

	renderAttention := func() {
		c := ui.Current()
		e.s.attachView(c)
		c.SetTheme(theme.Pieces())
		ui.Dynamic(func() {
			_ = e.s.revSig().Get()
			e.s.consoleAttentionView()
		})
	}

	// 1. Empty state
	tt := ui.NewTester(renderAttention, 960, 720)
	settle(tt)
	joined := strings.Join(tt.Texts(), " | ")
	if !strings.Contains(joined, "需要我") || !strings.Contains(joined, "目前没有需要你决策的事项") {
		t.Fatalf("expected empty attention view text, got: %s", joined)
	}

	// 2. Populate all 4 attention categories
	cc := &confirmCard{
		req: mcpserver.ConfirmRequest{
			Title: "清理临时构建缓存",
			Verb:  "清理",
			Items: []string{"rm -rf /tmp/build-cache"},
		},
		answer: make(chan bool, 1),
		state:  confirmPending,
	}
	e.s.addMsg(&message{role: roleCard, confirm: cc, done: true})

	ib, err := e.data.Inbox.Add(apps.NewInboxItem{
		ExternalID: "attn-ui-ibx",
		Kind:       apps.InboxApproval,
		Title:      "PR #508 变更审批",
		Body:       "请确认发布说明无误",
	})
	if err != nil {
		t.Fatalf("Inbox.Add: %v", err)
	}

	_ = bgStore.Register(bgmgr.Checkpoint{
		TaskID:          "bg-ui-1",
		Title:           "全量单测巡检",
		OriginSessionID: mainSessionID,
		Prompt:          "run tests",
		Status:          bgmgr.StatusRunning,
	})
	_, _ = bgStore.Suspend("bg-ui-1", "tool_errors", "连续 3 次工具报错，是否重试？", "")

	e.s.sess.records = append(e.s.sess.records, SessionRecord{
		ID:        "side-ui-unread",
		Kind:      "side",
		Title:     "设计走查会话",
		Preview:   "已整理 5 条 M3E 视觉建议",
		Unread:    true,
		CreatedAt: *e.now,
		UpdatedAt: *e.now,
	})
	e.s.invalidate()
	settle(tt)

	joined = strings.Join(tt.Texts(), " | ")
	for _, want := range []string{
		"需要我", "全部标为已读",
		"清理临时构建缓存", "允许执行", "取消",
		"PR #508 变更审批", "打开收件箱", "批准", "忽略",
		"全量单测巡检", "查看后台任务", "重试",
		"设计走查会话", "立即查看 →",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("consoleAttentionView missing %q; texts=%s", want, joined)
		}
	}

	// 3. Click "允许执行" -> resolves confirm card with true
	if err := tt.Click("允许执行"); err != nil {
		t.Fatalf("click 允许执行: %v", err)
	}
	select {
	case ok := <-cc.answer:
		if !ok {
			t.Fatalf("expected confirm answer true, got false")
		}
	case <-time.After(time.Second):
		t.Fatalf("confirm channel did not receive approval")
	}
	if cc.state != confirmYes {
		t.Fatalf("expected confirmYes, got %v", cc.state)
	}

	// 4. Click "批准" -> resolves inbox item to done
	settle(tt)
	if err := tt.Click("批准"); err != nil {
		t.Fatalf("click 批准: %v", err)
	}
	gotIB, ok := e.data.Inbox.Get(ib.ID)
	if !ok || gotIB.Status != apps.InboxDone {
		t.Fatalf("expected inbox item done after clicking 批准, got %+v", gotIB)
	}

	// 5. Click "立即查看 →" -> switches session and clears Unread
	settle(tt)
	if err := tt.Click("立即查看 →"); err != nil {
		t.Fatalf("click 立即查看 →: %v", err)
	}
	if e.s.sess.activeID != "side-ui-unread" {
		t.Fatalf("expected active session side-ui-unread, got %q", e.s.sess.activeID)
	}
	if rec := e.s.activeSession(); rec == nil || rec.Unread {
		t.Fatalf("expected switched session to have Unread=false, got %+v", rec)
	}
}

func TestAttentionLitePillHeadless(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.uiChinese = true

	renderPill := func() {
		c := ui.Current()
		e.s.attachView(c)
		c.SetTheme(theme.Pieces())
		ui.Dynamic(func() {
			_ = e.s.revSig().Get()
			ui.Column().Style(style.Width(style.Fill), style.Padding(12)).Children(func() {
				e.s.liteAttentionPill()
			})
		})
	}

	// 1. Zero attention items -> renders nothing
	tt := ui.NewTester(renderPill, 560, 120)
	settle(tt)
	if len(tt.Texts()) != 0 {
		t.Fatalf("expected empty liteAttentionPill when count==0, got texts: %v", tt.Texts())
	}

	// 2. Multiple non-confirm items -> summary pill
	_, _ = e.data.Inbox.Add(apps.NewInboxItem{
		ExternalID: "lite-ibx-1",
		Kind:       apps.InboxA2A,
		Title:      "A2A 进度询问",
	})
	e.s.sess.records = append(e.s.sess.records, SessionRecord{
		ID:      "side-lite-1",
		Kind:    "side",
		Title:   "文档润色",
		Preview: "完成",
		Unread:  true,
	})
	e.s.invalidate()
	settle(tt)
	joined := strings.Join(tt.Texts(), " | ")
	if !strings.Contains(joined, "2 项需要你确认 · 点击处理") {
		t.Fatalf("expected compact count summary pill, got: %s", joined)
	}

	// 3. Pending confirm -> shows top confirm title + direct 允许 / 拒绝 mini buttons
	cc := &confirmCard{
		req: mcpserver.ConfirmRequest{
			Title: "执行数据库迁移脚本",
			Verb:  "执行",
		},
		answer: make(chan bool, 1),
		state:  confirmPending,
	}
	e.s.addMsg(&message{role: roleCard, confirm: cc, done: true})
	settle(tt)

	joined = strings.Join(tt.Texts(), " | ")
	for _, want := range []string{"执行数据库迁移脚本", "允许", "拒绝"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("liteAttentionPill missing %q; texts=%s", want, joined)
		}
	}

	if err := tt.Click("拒绝"); err != nil {
		t.Fatalf("click 拒绝 in liteAttentionPill: %v", err)
	}
	select {
	case ok := <-cc.answer:
		if ok {
			t.Fatalf("expected confirm answer false after clicking 拒绝, got true")
		}
	case <-time.After(time.Second):
		t.Fatalf("confirm channel did not receive denial")
	}
}

func waitForPTYOutput(t *testing.T, fn func() []string, substr string, timeout time.Duration) []string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last []string
	for time.Now().Before(deadline) {
		last = fn()
		if strings.Contains(strings.Join(last, "\n"), substr) {
			return last
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for PTY output %q; got:\n%s", substr, strings.Join(last, "\n"))
	return last
}

func TestPTYDrawerLifecycleAndExecution(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.uiChinese = true
	defer e.s.closeAllPTYSessions()

	workDir := t.TempDir()
	baseGoroutines := runtime.NumGoroutine()

	// 1. Spawn session PTY via ensureSessionPTY
	sess, err := e.s.ensureSessionPTY("wb-pty-1", workDir)
	if err != nil {
		t.Fatalf("ensureSessionPTY: %v", err)
	}
	if !sess.Running() {
		t.Fatalf("expected PTY session to be running")
	}
	// Re-calling ensureSessionPTY returns the same live session.
	same, err := e.s.ensureSessionPTY("wb-pty-1", workDir)
	if err != nil || same != sess {
		t.Fatalf("expected idempotent ensureSessionPTY, got %p vs %p (err=%v)", same, sess, err)
	}

	// 2. Run a real command and verify SnapshotLines + OnUpdate wiring
	if err := sess.SendLine("echo DRAWER_PTY_OK"); err != nil {
		t.Fatalf("SendLine: %v", err)
	}
	waitForPTYOutput(t, func() []string { return sess.SnapshotLines(300) }, "DRAWER_PTY_OK", 5*time.Second)

	// Drain queued onMain invalidations from OnUpdate callback.
	e.s.runQueued()

	// 3. Test visual Clear + subsequent output
	e.s.clearPTYOutput("wb-pty-1")
	if vis := e.s.visiblePTYLines("wb-pty-1", sess, 300); len(vis) != 0 {
		t.Fatalf("expected 0 visible lines right after clearPTYOutput, got %v", vis)
	}
	if err := sess.SendLine("echo AFTER_CLEAR_OK"); err != nil {
		t.Fatalf("SendLine after clear: %v", err)
	}
	waitForPTYOutput(t, func() []string { return e.s.visiblePTYLines("wb-pty-1", sess, 300) }, "AFTER_CLEAR_OK", 5*time.Second)

	// 4. Test Interrupt (Ctrl+C) on a blocking sleep command
	if err := sess.SendLine("sleep 30"); err != nil {
		t.Fatalf("SendLine sleep: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := sess.Interrupt(); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	if err := sess.SendLine("echo AFTER_SIGINT_OK"); err != nil {
		t.Fatalf("SendLine after interrupt: %v", err)
	}
	waitForPTYOutput(t, func() []string { return sess.SnapshotLines(300) }, "AFTER_SIGINT_OK", 5*time.Second)

	// 5. Headless UI test for consolePTYTerminalDrawer (both 交互终端 & 执行日志 tabs)
	e.s.sess.activeID = "wb-pty-1"
	traceRendered := false
	renderDrawer := func() {
		c := ui.Current()
		e.s.attachView(c)
		c.SetTheme(theme.Pieces())
		ui.Dynamic(func() {
			_ = e.s.revSig().Get()
			e.s.consolePTYTerminalDrawer(220, func() {
				traceRendered = true
				ui.Text("TRACE_ENTRY_MARKER").Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink2))
			})
		})
	}

	tt := ui.NewTester(renderDrawer, 880, 240)
	settle(tt)
	joined := strings.Join(tt.Texts(), " | ")
	for _, want := range []string{"交互终端", "执行日志", "Ctrl+C", "清空", "重启", "运行", "AFTER_SIGINT_OK"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("PTY drawer live tab missing %q; texts=%s", want, joined)
		}
	}

	// Switch to 执行日志 tab
	if err := tt.Click("执行日志"); err != nil {
		t.Fatalf("click 执行日志 tab: %v", err)
	}
	settle(tt)
	if !traceRendered || !strings.Contains(strings.Join(tt.Texts(), " | "), "TRACE_ENTRY_MARKER") {
		t.Fatalf("expected traceLogsView to render in 执行日志 tab; texts=%v", tt.Texts())
	}

	// 6. Close all PTY sessions and verify no leaked processes / goroutines
	e.s.closeAllPTYSessions()
	if sess.Running() {
		t.Fatalf("expected PTY session to stop after closeAllPTYSessions")
	}

	// Give runtime a brief window to reap exited goroutines.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseGoroutines+2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > baseGoroutines+4 {
		t.Fatalf("possible goroutine leak after closeAllPTYSessions: before=%d after=%d", baseGoroutines, after)
	}
	_ = fmt.Sprint("ok")
}
