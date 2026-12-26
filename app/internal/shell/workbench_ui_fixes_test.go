package shell

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/imbridge"
)

func TestConsoleDraftIsolationAndNoReverseOverwrite(t *testing.T) {
	e := newEnv(t)
	e.s.ShowConsole("test")
	wbA := e.s.StartWorkbenchSession("工作台 A")
	wbB := e.s.StartWorkbenchSession("工作台 B")

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	// Type draft into wbB via live signal (simulating user typing without touching inputDraft first)
	inSig := e.s.strSig("console:input", &e.s.console.inputDraft)
	e.s.console.inputDraft = "stale-draft"
	inSig.Set("live-typing-in-B")

	// Arbitrary invalidate must NOT overwrite inSig with stale inputDraft!
	e.s.invalidate()
	settle(ct)
	if got := inSig.Peek(); got != "live-typing-in-B" {
		t.Fatalf("invalidate reverse-overwrote inSig: got %q want %q", got, "live-typing-in-B")
	}

	// Switch to wbA -> wbB's draft must NOT pollute wbA!
	e.s.switchSession(wbA.ID)
	settle(ct)
	if got := inSig.Peek(); got != "" {
		t.Fatalf("cross-session draft leak into wbA: got %q want empty", got)
	}

	// Type draft in wbA
	inSig.Set("draft-only-for-A")
	e.s.stashConsoleDraft(wbA.ID, "draft-only-for-A")

	// Switch back to wbB -> wbB's own draft is restored!
	e.s.switchSession(wbB.ID)
	settle(ct)
	if got := inSig.Peek(); got != "live-typing-in-B" {
		t.Fatalf("expected wbB draft restored, got %q", got)
	}

	// Switch back to wbA -> wbA's own draft is restored!
	e.s.switchSession(wbA.ID)
	settle(ct)
	if got := inSig.Peek(); got != "draft-only-for-A" {
		t.Fatalf("expected wbA draft restored, got %q", got)
	}

	// Running mode with non-empty draft shows BOTH Queue ("排队") and Steer ("插话纠偏") buttons.
	e.s.chat.running = true
	e.s.invalidate()
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"排队", "插话纠偏", "停止"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("running workbench composer missing %q in: %s", want, joined)
		}
	}
}

func TestTruncateRunesUTF8Safety(t *testing.T) {
	cn := "这是一段包含中文和表情🚀的长文本用于验证按字符截断绝不产生乱码"
	for _, n := range []int{1, 5, 10, 12, 20, 100} {
		got := truncateRunes(cn, n, "…")
		if !utf8.ValidString(got) {
			t.Fatalf("truncateRunes(%d) produced invalid UTF-8: %q", n, got)
		}
		if strings.ContainsRune(got, utf8.RuneError) {
			t.Fatalf("truncateRunes(%d) produced replacement char: %q", n, got)
		}
		if utf8.RuneCountInString(cn) > n {
			if !strings.HasSuffix(got, "…") {
				t.Fatalf("expected suffix for n=%d, got %q", n, got)
			}
			body := strings.TrimSuffix(got, "…")
			if utf8.RuneCountInString(body) != n {
				t.Fatalf("expected %d runes before suffix, got %d (%q)", n, utf8.RuneCountInString(body), body)
			}
		} else if got != cn {
			t.Fatalf("expected unmodified string for n=%d, got %q", n, got)
		}
	}
}

func TestBizStorePersistsExtendedMetaAndWorkbenchDirs(t *testing.T) {
	e1 := newEnv(t)
	if err := e1.s.bizSetDomainEnabled("growth-campaign", false); err != nil {
		t.Fatalf("bizSetDomainEnabled: %v", err)
	}
	if err := e1.s.bizSetProjectScope("proj-1", "isolated"); err != nil {
		t.Fatalf("bizSetProjectScope: %v", err)
	}
	if err := e1.s.bizSetProjectDomainOverride("proj-1", "client-delivery"); err != nil {
		t.Fatalf("bizSetProjectDomainOverride: %v", err)
	}
	if err := e1.s.bizSetProjectMembers("proj-1", []string{"林", "王", "赵"}); err != nil {
		t.Fatalf("bizSetProjectMembers: %v", err)
	}
	if err := e1.s.bizSetWorkbenchDir("wb-99", "/tmp/demo-repo"); err != nil {
		t.Fatalf("bizSetWorkbenchDir: %v", err)
	}

	// Simulate app restart with a brand-new Shell pointing at the same store.Dir
	s2 := &Shell{dir: e1.s.dir, data: e1.data, mem: e1.s.mem}
	ve2 := viewsExt(s2)
	if ve2.isDomainEnabled("growth-campaign") {
		t.Fatalf("expected growth-campaign disabled after reload")
	}
	if !ve2.isDomainEnabled("product-dev") {
		t.Fatalf("expected product-dev still enabled after reload")
	}
	if got := ve2.projectScopes["proj-1"]; got != "isolated" {
		t.Fatalf("expected projectScopes[proj-1]=isolated, got %q", got)
	}
	if got := ve2.projectDomainOverride["proj-1"]; got != "client-delivery" {
		t.Fatalf("expected projectDomainOverride[proj-1]=client-delivery, got %q", got)
	}
	if got := ve2.projectMembers["proj-1"]; len(got) != 3 || got[2] != "赵" {
		t.Fatalf("expected persisted members, got %+v", got)
	}
	if got := s2.bizWorkbenchDir("wb-99"); got != "/tmp/demo-repo" {
		t.Fatalf("expected persisted workbench dir /tmp/demo-repo, got %q", got)
	}
}

func TestPTYDrawerNoAutoRestartOnExitEmptyEnterMultiTabAndErrorIsolation(t *testing.T) {
	e := newEnv(t)
	defer e.s.closeAllPTYSessions()

	workDir := t.TempDir()
	wb := e.s.StartWorkbenchSession("PTY 实测")
	_ = e.s.bizSetWorkbenchDir(wb.ID, workDir)

	// 1. defaultPTYWorkDir prefers WorktreePath -> bizWorkbenchDir -> mem.Root
	if got := e.s.defaultPTYWorkDir(); got != workDir {
		t.Fatalf("expected defaultPTYWorkDir=%q, got %q", workDir, got)
	}
	wtDir := t.TempDir()
	e.s.sessionByID(wb.ID).WorktreePath = wtDir
	if got := e.s.defaultPTYWorkDir(); got != wtDir {
		t.Fatalf("expected defaultPTYWorkDir to prefer WorktreePath=%q, got %q", wtDir, got)
	}
	e.s.sessionByID(wb.ID).WorktreePath = ""

	// 2. Spawn PTY and verify empty Enter sends "\r" without error
	sess, err := e.s.ensureSessionPTY(wb.ID, workDir)
	if err != nil {
		t.Fatalf("ensureSessionPTY: %v", err)
	}
	if err := e.s.sendPTYCommand(wb.ID, ""); err != nil {
		t.Fatalf("empty Enter sendPTYCommand failed: %v", err)
	}

	// 3. Per-session error isolation
	st := ptyExt(e.s)
	st.mu.Lock()
	st.setErrLocked("other-session", "simulated failure")
	gotOwn := st.errForLocked(wb.ID)
	gotOther := st.errForLocked("other-session")
	st.mu.Unlock()
	if gotOwn != "" || gotOther != "simulated failure" {
		t.Fatalf("PTY lastErr must be isolated per session: own=%q other=%q", gotOwn, gotOther)
	}

	// 4. Multi-tab creation and close
	tab2 := e.s.addPTYTab(wb.ID)
	if tab2 == wb.ID || tab2 == "" {
		t.Fatalf("expected distinct second tab key, got %q", tab2)
	}
	st.mu.Lock()
	tabCount := len(st.tabs[wb.ID])
	st.mu.Unlock()
	if tabCount != 2 {
		t.Fatalf("expected 2 PTY tabs, got %d", tabCount)
	}
	e.s.closePTYTab(wb.ID, tab2)
	st.mu.Lock()
	tabCount = len(st.tabs[wb.ID])
	st.mu.Unlock()
	if tabCount != 1 {
		t.Fatalf("expected 1 PTY tab after closing tab2, got %d", tabCount)
	}

	// 5. Exit shell -> stays in Exited state, rendering drawer MUST NOT auto-restart!
	if err := e.s.sendPTYCommand(wb.ID, "exit"); err != nil {
		t.Fatalf("send exit: %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && sess.Running() {
		time.Sleep(25 * time.Millisecond)
	}
	if sess.Running() {
		t.Fatalf("expected PTY shell to exit after `exit` command")
	}

	pt := ui.NewTester(func() {
		ui.Themed(e.s.themeSig()).Children(func() {
			e.s.consolePTYTerminalDrawer(220, nil)
		})
	}, 720, 260)
	settle(pt)

	st.mu.Lock()
	afterSess := st.sessions[wb.ID]
	st.mu.Unlock()
	if afterSess != sess || afterSess.Running() {
		t.Fatalf("rendering PTY drawer after exit must NOT auto-restart the shell!")
	}
	joined := strings.Join(pt.Texts(), " | ")
	if !strings.Contains(joined, "已结束") || !strings.Contains(joined, "重启") {
		t.Fatalf("expected Exited status & Restart button in PTY drawer, got: %s", joined)
	}
}

func TestNonGitDirTruthfulStatusAndBoundGitRepo(t *testing.T) {
	e := newEnv(t)
	e.s.ShowConsole("test")
	wb := e.s.StartWorkbenchSession("非 Git 目录验证")

	// Default temp workspace is NOT a git repo -> wbGitBranch MUST return "" (never fake "main")
	if b := e.s.wbGitBranch(true); b != "" {
		t.Fatalf("non-git workspace must return empty branch, got %q", b)
	}

	e.s.console.wbDetailsOpen = true
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "非 Git 目录") {
		t.Fatalf("expected Thread Details to show '非 Git 目录', got: %s", joined)
	}

	// Bind a real local git repository via bizSetWorkbenchDir -> branch & files reflect real repo
	repoDir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "feat/bound-repo"},
		{"config", "user.email", "qa@example.com"},
		{"config", "user.name", "QA"},
	} {
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
	_ = os.WriteFile(filepath.Join(repoDir, "hello.go"), []byte("package main\n"), 0o644)
	_ = exec.Command("git", "-C", repoDir, "add", ".").Run()
	_ = exec.Command("git", "-C", repoDir, "commit", "-m", "init").Run()

	_ = e.s.bizSetWorkbenchDir(wb.ID, repoDir)
	e.s.wbInvalidateGitCache()
	if got := e.s.wbGitBranch(true); got != "feat/bound-repo" {
		t.Fatalf("expected real branch feat/bound-repo, got %q", got)
	}
	files := e.s.listWorkspaceFiles(10)
	foundHello := false
	for _, f := range files {
		if f.rel == "hello.go" {
			foundHello = true
			break
		}
	}
	if !foundHello {
		t.Fatalf("expected listWorkspaceFiles to scan bound repoDir and find hello.go, got %+v", files)
	}
}

func TestStepSummaryClassificationAndLiveStreamingAndDefaultUnsettled(t *testing.T) {
	e := newEnv(t)
	e.s.ShowConsole("test")
	_ = e.s.StartWorkbenchSession("流式与分类验证")

	// 1. Domain tools must NOT be misclassified as file reads
	for _, toolName := range []string{"todo_list", "mcp__agentlite__todo_list", "memory_read", "memory_search", "quick_calc"} {
		st := stepItem{tool: toolName, doneL: toolName, done: true}
		if isReadLikeStep(st) {
			t.Fatalf("tool %q must NOT be classified as read-like file tool", toolName)
		}
	}
	for _, toolName := range []string{"read_file", "grep", "list_dir"} {
		st := stepItem{tool: toolName, doneL: toolName, done: true}
		if !isReadLikeStep(st) {
			t.Fatalf("tool %q SHOULD be classified as read-like file tool", toolName)
		}
	}

	summary, _ := e.s.wbWorklogSummary([]stepItem{
		{tool: "todo_list", doneL: "todo_list", done: true},
		{tool: "quick_calc", doneL: "quick_calc", done: true},
	})
	if strings.Contains(summary, "读取了") {
		t.Fatalf("todo_list + quick_calc must not say '读取了', got %q", summary)
	}
	if !strings.Contains(summary, "调用了 2 项工具") {
		t.Fatalf("expected '调用了 2 项工具', got %q", summary)
	}

	// 2. Live streaming response renders immediately while !m.done
	e.s.chat.running = true
	e.s.turnStart = time.Now().Add(-3 * time.Second)
	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "写一段架构说明"},
		{id: 2, role: roleAgent, text: "正在输出的流式正文第一段", done: false, provisional: false},
	}
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "正在输出的流式正文第一段") {
		t.Fatalf("expected live streaming reply rendered while !m.done, got: %s", joined)
	}
	if !strings.Contains(joined, "正在流式生成") {
		t.Fatalf("expected live streaming indicator, got: %s", joined)
	}

	// 3. After completion: hides removed 待确认 status and hides 查看 Diff (+0 -0) when diff cache is empty
	e.s.chat.running = false
	e.s.chat.msgs[1].done = true
	e.s.console.wbDiffCache = nil
	e.s.invalidate()
	settle(ct)
	joined = strings.Join(ct.Texts(), " | ")
	if strings.Contains(joined, "待确认 · 轮次 #1") {
		t.Fatalf("must not render removed 待确认 status, got: %s", joined)
	}
	if strings.Contains(joined, "查看 Diff (+0 -0)") {
		t.Fatalf("must hide meaningless '查看 Diff (+0 -0)' when no diff exists, got: %s", joined)
	}
}

type failingTreeBackend struct {
	*mockRichBackend
	forkErr   error
	rewindErr error
	switchErr error
	sessMsgs  []agent.SessionMessage
}

func (b *failingTreeBackend) ForkSessionAt(targetEntryID, name string) (string, error) {
	if b.forkErr != nil {
		return "", b.forkErr
	}
	return b.mockRichBackend.ForkSessionAt(targetEntryID, name)
}

func (b *failingTreeBackend) RewindSessionTo(beforeEntryID string) ([]agent.SessionMessage, error) {
	if b.rewindErr != nil {
		return nil, b.rewindErr
	}
	return b.mockRichBackend.RewindSessionTo(beforeEntryID)
}

func (b *failingTreeBackend) SwitchSession(sessionPath string) ([]agent.SessionMessage, error) {
	if b.switchErr != nil {
		return nil, b.switchErr
	}
	return b.mockRichBackend.SwitchSession(sessionPath)
}

func (b *failingTreeBackend) SessionMessages() []agent.SessionMessage {
	if len(b.sessMsgs) > 0 {
		return b.sessMsgs
	}
	return b.mockRichBackend.SessionMessages()
}

func TestForkAndRewindErrorHandlingOrdinalMatchAndMetadataSync(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	backends := map[string]*failingTreeBackend{}
	e.s.backendFactory = func(sessID, sDir, sBGDir string) (agent.Backend, error) {
		mu.Lock()
		defer mu.Unlock()
		b := &failingTreeBackend{mockRichBackend: newMockRichBackend(sessID, sDir)}
		backends[sessID] = b
		return b, nil
	}

	e.s.ShowConsole("test")
	wb := e.s.StartWorkbenchSession("容错校验")
	e.s.chat.msgs = []*message{
		{id: 10, role: roleUser, text: "检查代码"},
		{id: 11, role: roleAgent, text: "第一轮结果", done: true, entryID: "e-a1"},
		{id: 12, role: roleUser, text: "检查代码并运行测试"},
		{id: 13, role: roleAgent, text: "第二轮结果", done: true, entryID: "e-a2"},
	}
	e.s.chat.next = 13

	mu.Lock()
	parentB := backends[wb.ID]
	mu.Unlock()

	// 1. Fork error must NOT create empty-shell session
	parentB.forkErr = errors.New("disk full")
	beforeCount := len(e.s.sess.records)
	e.s.wbForkAtMessage(11)
	if len(e.s.sess.records) != beforeCount || e.s.sess.activeID != wb.ID {
		t.Fatalf("ForkSessionAt error must abort fork cleanly without creating a new session")
	}

	// 2. Successful fork preserves monotonic s.chat.next and syncs MsgCount & Preview
	parentB.forkErr = nil
	e.s.wbForkAtMessage(11)
	if e.s.chat.next <= 13 {
		t.Fatalf("wbForkAtMessage must NEVER reset or shrink s.chat.next (got %d, was 13)", e.s.chat.next)
	}
	forkRec := e.s.activeSession()
	if forkRec.MsgCount != 2 || !strings.Contains(forkRec.Preview, "第一轮结果") {
		t.Fatalf("expected fork metadata synced (MsgCount=2, Preview='第一轮结果'), got %+v", forkRec)
	}

	// Switch back to parent for Rewind tests
	e.s.switchSession(wb.ID)
	parentB.sessMsgs = []agent.SessionMessage{
		{EntryID: "e-u1", Role: "user", Text: "检查代码"},
		{EntryID: "e-a1", Role: "assistant", Text: "第一轮结果"},
		{EntryID: "e-u2", Role: "user", Text: "检查代码并运行测试"},
		{EntryID: "e-a2", Role: "assistant", Text: "第二轮结果"},
	}

	// 3. Rewind error must NOT truncate UI messages
	parentB.rewindErr = errors.New("busy streaming")
	ext := wbExt(e.s)
	ext.rewindModalOpen = true
	ext.rewindMsgID = 10
	ext.rewindTurnNum = 1
	ext.rewindPrompt = "检查代码"
	e.s.wbConfirmRewind()
	if len(e.s.chat.msgs) != 4 {
		t.Fatalf("RewindSessionTo error must NOT truncate UI msgs, got len=%d", len(e.s.chat.msgs))
	}

	// 4. Rewind on Turn 1 (substring of Turn 2!) must match e-u1 by ordinal, NOT e-u2!
	parentB.rewindErr = nil
	ext.rewindModalOpen = true
	ext.rewindMsgID = 10
	ext.rewindTurnNum = 1
	ext.rewindPrompt = "检查代码"
	e.s.wbConfirmRewind()
	parentB.mu.Lock()
	rewinds := append([]string(nil), parentB.rewindCalls...)
	parentB.mu.Unlock()
	if len(rewinds) != 1 || rewinds[0] != "e-u1" {
		t.Fatalf("expected ordinal rewind to e-u1 (not substring match e-u2), got %+v", rewinds)
	}
	if len(e.s.chat.msgs) != 0 {
		t.Fatalf("expected UI truncated to 0 msgs, got %d", len(e.s.chat.msgs))
	}
	if rec := e.s.activeSession(); rec.MsgCount != 0 || rec.Preview != "" {
		t.Fatalf("expected rewound metadata synced (MsgCount=0, Preview=''), got %+v", rec)
	}
}

func TestHubDedupNoticeAutoClearWorkbenchManagePanelTitleAndFeishuReply(t *testing.T) {
	e := newEnv(t)
	e.s.ShowConsole("test")

	// 1. Hub Popover has unified "任务" (not duplicate "定时任务"); "扩展" moved into Settings
	e.s.console.hubMenuOpen = true
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	hubTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(hubTxt, "任务") {
		t.Fatalf("Hub popover missing unified 任务: %s", hubTxt)
	}
	if _, ok := ct.Find("扩展"); ok {
		t.Fatalf("Hub popover must not list the retired 扩展 view: %s", hubTxt)
	}
	if strings.Contains(hubTxt, "定时任务") {
		t.Fatalf("Hub popover must not contain legacy 定时任务 entry: %s", hubTxt)
	}
	e.s.console.hubMenuOpen = false

	// 2. Views notice clears automatically when switching views
	e.s.consoleSwitchView(cViewHooks)
	e.s.viewsSetNotice("已保存 Hook 到 hooks.json")
	if viewsExt(e.s).notice == "" {
		t.Fatalf("expected notice set on hooks view")
	}
	e.s.consoleSwitchView(cViewSettings)
	if viewsExt(e.s).notice != "" {
		t.Fatalf("expected views notice cleared after switching view, got %q", viewsExt(e.s).notice)
	}

	// 3. Workbench rename & delete + Panel workbench banner title
	wb := e.s.StartWorkbenchSession("旧工作台名")
	if !e.s.renameWorkbenchSession(wb.ID, "新工作台名") {
		t.Fatalf("renameWorkbenchSession failed")
	}
	if got := e.s.sessionByID(wb.ID).Title; got != "新工作台名" {
		t.Fatalf("expected renamed title, got %q", got)
	}
	// Panel Mode 2 banner displays "工作台 · 新工作台名" (NOT "旁聊 · ...")
	pt := ui.NewTester(func() {
		ui.Themed(e.s.themeSig()).Children(func() {
			e.s.sideChatBanner()
		})
	}, 400, 80)
	settle(pt)
	pTxt := strings.Join(pt.Texts(), " | ")
	if !strings.Contains(pTxt, "工作台 · 新工作台名") || strings.Contains(pTxt, "旁聊 · 新工作台名") {
		t.Fatalf("Panel banner must label workbench as '工作台 · ...', got: %s", pTxt)
	}

	e.s.deleteWorkbenchSession(wb.ID)
	if e.s.sessionByID(wb.ID) != nil {
		t.Fatalf("expected workbench session deleted")
	}

	// 4. Feishu bidirectional inbox reply wires through FeishuBridge.SendText
	var gotMu sync.Mutex
	var gotReceiveID, gotText string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/auth/v3/tenant_access_token/internal"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok-1", "expire": 7200})
		case strings.HasSuffix(r.URL.Path, "/im/v1/messages"):
			raw, _ := io.ReadAll(r.Body)
			var payload map[string]any
			_ = json.Unmarshal(raw, &payload)
			gotMu.Lock()
			gotReceiveID, _ = payload["receive_id"].(string)
			gotText, _ = payload["content"].(string)
			gotMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	e.s.feishuBridge = imbridge.NewFeishuBridge(imbridge.FeishuConfig{
		AppID:     "cli_test",
		AppSecret: "sec_test",
		APIBase:   srv.URL,
	})
	item, err := e.data.Inbox.Add(apps.NewInboxItem{
		Kind:       apps.InboxTriage,
		Source:     "feishu",
		Title:      "飞书群消息",
		Body:       "请确认发布窗口",
		ThreadID:   "oc_feishu_chat_42",
		ExternalID: "feishu:om_12345",
	})
	if err != nil {
		t.Fatalf("add feishu inbox item: %v", err)
	}

	e.s.consoleSwitchView(cViewInbox)
	ve := viewsExt(e.s)
	ve.inboxReplyID = item.ID
	e.s.setStr("console:ibx:reply", &ve.inboxReplyDraft, "已确认今晚 20:00 发布")
	e.s.invalidate()
	settle(ct)
	if err := ct.Click("发送回复"); err != nil {
		t.Fatalf("click 发送回复: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		gotMu.Lock()
		ok := gotReceiveID == "oc_feishu_chat_42" && strings.Contains(gotText, "已确认今晚 20:00 发布")
		gotMu.Unlock()
		if ok {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	gotMu.Lock()
	defer gotMu.Unlock()
	if gotReceiveID != "oc_feishu_chat_42" || !strings.Contains(gotText, "已确认今晚 20:00 发布") {
		t.Fatalf("expected Feishu SendText called with chat_id=oc_feishu_chat_42, got receive_id=%q content=%q", gotReceiveID, gotText)
	}
}
