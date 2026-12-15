package shell

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

func setupWorkbenchTestEnv(t *testing.T) (*env, *ui.Tester) {
	t.Helper()
	theme.SetSkin(theme.SkinPaper)
	t.Cleanup(func() { theme.SetSkin(theme.SkinPaper) })

	e := newEnv(t)
	e.s.mem = memory.Open(t.TempDir())
	e.s.ShowConsole("test")
	e.s.StartWorkbenchSession("Parity Workbench")
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	return e, ct
}

func TestWorkbenchEmptyStateRightSurfaceFix(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	if e.s.console.wbRightOpen {
		t.Fatalf("expected right panel closed initially")
	}
	if err := ct.Click("打开右侧 Diff / 文件面板"); err != nil {
		t.Fatalf("click wbe-2: %v", err)
	}
	settle(ct)

	if !e.s.console.wbRightOpen || e.s.console.wbRightTab != "diff" {
		t.Fatalf("expected wbe-2 to open right panel on diff tab, got open=%v tab=%q", e.s.console.wbRightOpen, e.s.console.wbRightTab)
	}
	if len(e.fake.Prompts) != 0 {
		t.Fatalf("expected wbe-2 NOT to call s.send, got prompts=%v", e.fake.Prompts)
	}
}

func TestWorkbenchTurnMinimapAndFocus(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)
	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "第一轮：\n分析模块边界与依赖关系"},
		{id: 2, role: roleStep, steps: []stepItem{{tool: "read_file", phase: "search", doneL: "read console.go", done: true}}},
		{id: 3, role: roleAgent, text: "第一轮分析完成。", done: true},
		{id: 4, role: roleUser, text: "第二轮：给出重构方案"},
		{id: 5, role: roleAgent, text: "第二轮方案已就绪。", done: true},
	}
	e.s.invalidate()
	settle(ct)

	ext := wbExt(e.s)
	// Quiet rail hides permanent "2/2" counter text and initializes activeTurnSig to latest turn.
	joined := strings.Join(ct.Texts(), " | ")
	if strings.Contains(joined, "2/2") {
		t.Fatalf("expected quiet minimap rail without permanent 2/2 text, got: %s", joined)
	}
	if ext.activeTurnSig == nil || ext.activeTurnSig.Peek() != 2 {
		t.Fatalf("expected initial activeTurnSig=2, got %v", ext.activeTurnSig)
	}

	// Verify tick metadata strips newlines and populates timestamp.
	ticks, total := e.s.wbCollectMinimapTicks()
	if total != 2 || len(ticks) != 2 {
		t.Fatalf("expected 2 minimap ticks, got total=%d len=%d", total, len(ticks))
	}
	if strings.Contains(ticks[0].promptPreview, "\n") || !strings.Contains(ticks[0].promptPreview, "第一轮：") {
		t.Fatalf("expected newline-stripped promptPreview, got %q", ticks[0].promptPreview)
	}
	if strings.TrimSpace(ticks[0].timestamp) == "" {
		t.Fatalf("expected non-empty tick timestamp")
	}

	// Clicking quiet rail tick Turn #1 updates focus & activeTurnSig with ZERO full rebuild.
	revBefore := e.s.revSig().Peek()
	if err := ct.Click("Turn #1"); err != nil {
		t.Fatalf("click minimap Turn #1: %v", err)
	}
	settle(ct)

	if got := e.s.revSig().Peek(); got != revBefore {
		t.Fatalf("expected minimap tick jump without full rebuild: rev %d -> %d", revBefore, got)
	}
	if ext.focusedTurnIdx != 1 {
		t.Fatalf("expected focusedTurnIdx=1, got %d", ext.focusedTurnIdx)
	}
	if ext.activeTurnSig.Peek() != 1 {
		t.Fatalf("expected activeTurnSig=1 after clicking Turn #1, got %d", ext.activeTurnSig.Peek())
	}
	joined = strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "当前聚焦 · 轮次 #1") {
		t.Fatalf("expected focused turn #1 indicator, got: %s", joined)
	}

	// Hovering rail expands solid catalog card with header counter, quick actions & all turns.
	if err := ct.Hover("Turn #1"); err != nil {
		t.Fatalf("hover minimap Turn #1: %v", err)
	}
	settle(ct)

	joined = strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"轮次 1 / 2", "顶部", "最新", "01", "02", "第二轮：给出重构方案"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected expanded minimap catalog to contain %q, got: %s", want, joined)
		}
	}

	// Quick button "最新" jumps back to latest turn reactively.
	if err := ct.Click("最新"); err != nil {
		t.Fatalf("click minimap 最新: %v", err)
	}
	settle(ct)
	if ext.activeTurnSig.Peek() != 2 {
		t.Fatalf("expected activeTurnSig=2 after clicking 最新, got %d", ext.activeTurnSig.Peek())
	}
	joined = strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "轮次 2 / 2") {
		t.Fatalf("expected reactive catalog header 轮次 2 / 2, got: %s", joined)
	}

	// Verify >24 turns uniform sampling caps rail ticks at 20 while preserving first & last turn.
	many := make([]wbMinimapTick, 30)
	for i := range many {
		many[i] = wbMinimapTick{turnIdx: i + 1, isUser: true, label: "Turn"}
	}
	sampled := wbSampleMinimapTicks(many)
	if len(sampled) != 20 || sampled[0].turnIdx != 1 || sampled[len(sampled)-1].turnIdx != 30 {
		t.Fatalf("expected 30 turns sampled to 20 ticks spanning 1..30, got len=%d first=%d last=%d", len(sampled), sampled[0].turnIdx, sampled[len(sampled)-1].turnIdx)
	}
}

func TestWorkbenchModelModeThoughtSpeedPopover(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	// Open 2-column popover from composer trigger
	if err := ct.Click("deepseek-v4-flash low"); err != nil {
		t.Fatalf("click model trigger: %v", err)
	}
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"deepseek-v4-flash", "deepseek-v4-pro", "思考深度", "auto-safe", "⌘1"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("model popover missing %q in %s", want, joined)
		}
	}
	// Strictly NO fake/unwired non-DeepSeek entries
	for _, forbidden := range []string{"claude-sonnet-4", "claude-opus-4", "gemini-2.5-pro"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("model popover must not include unwired model %q, got: %s", forbidden, joined)
		}
	}

	// Select model deepseek-v4-pro -> persists ONLY on SessionRecord (does NOT pollute global settings) and auto-closes popover
	origGlobalModel := e.s.settings.get().Model
	if err := ct.Click("deepseek-v4-pro"); err != nil {
		t.Fatalf("click deepseek-v4-pro: %v", err)
	}
	settle(ct)
	if got := e.s.settings.get().Model; got != origGlobalModel {
		t.Fatalf("workbench model switch must NOT pollute global settings: got %q want %q", got, origGlobalModel)
	}
	if rec := e.s.activeSession(); rec == nil || rec.Model != "deepseek-v4-pro" {
		t.Fatalf("expected SessionRecord.Model=deepseek-v4-pro, got %+v", rec)
	}
	if wbExt(e.s).modelPopOpen {
		t.Fatalf("expected model popover to auto-close after selecting model")
	}

	// Re-open popover to adjust Permission Mode & Thought_level
	// (deepseek-v4-pro supports off/high/max, so low clamps to high to match pi-go!)
	if err := ct.Click("deepseek-v4-pro high"); err != nil {
		t.Fatalf("re-open model popover: %v", err)
	}
	settle(ct)

	// Switch Permission Mode -> ask (persists on SessionRecord, trigger shows · ask)
	if err := ct.Click("ask"); err != nil {
		t.Fatalf("click permission ask: %v", err)
	}
	settle(ct)
	if rec := e.s.activeSession(); rec == nil || rec.PermissionMode != "ask" {
		t.Fatalf("expected PermissionMode=ask, got %+v", rec)
	}
	joined = strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "· ask") {
		t.Fatalf("expected · ask trigger text, got: %s", joined)
	}

	// Switch Thinking Depth -> max (persists ONLY on SessionRecord, does NOT pollute global settings)
	origGlobalThinking := e.s.settings.get().Thinking
	if err := ct.Click("Thought max"); err != nil {
		t.Fatalf("click thought max: %v", err)
	}
	settle(ct)
	if got := e.s.settings.get().Thinking; got != origGlobalThinking {
		t.Fatalf("workbench thinking switch must NOT pollute global settings: got %q want %q", got, origGlobalThinking)
	}
	if rec := e.s.activeSession(); rec == nil || rec.Thinking != "max" {
		t.Fatalf("expected SessionRecord.Thinking=max, got %+v", rec)
	}

	// Filter models via modelQuery
	wbExt(e.s).modelQuery = "pro"
	e.s.invalidate()
	settle(ct)
	joined = strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "deepseek-v4-pro") || strings.Contains(joined, "deepseek-v4-flash") {
		t.Fatalf("expected filtered model list to include deepseek-v4-pro and exclude deepseek-v4-flash, got: %s", joined)
	}
}

func TestWorkbenchContextChipsAndPicker(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	// Seed real workspace file, project, and skill
	if err := os.WriteFile(filepath.Join(e.s.mem.Root(), "architecture.md"), []byte("# Arch\nHello"), 0o644); err != nil {
		t.Fatalf("write workspace file: %v", err)
	}
	if _, err := e.s.mem.CreateProjectSpace("proj-alpha", "Alpha 协作项目", "product-dev", "desc"); err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	if e.s.skStore != nil {
		_, _ = e.s.skStore.Save("code-audit", "# Code Audit\nAudit changes carefully.")
	}
	e.s.invalidate()
	settle(ct)

	// Open Context @ picker
	if err := ct.Click("+ @ 上下文"); err != nil {
		t.Fatalf("click + @ context btn: %v", err)
	}
	settle(ct)

	// Pick file & project
	if err := ct.Click("@architecture.md"); err != nil {
		t.Fatalf("click @architecture.md: %v", err)
	}
	if err := ct.Click("@Alpha 协作项目"); err != nil {
		t.Fatalf("click @Alpha 协作项目: %v", err)
	}
	settle(ct)

	if len(wbExt(e.s).chips) != 2 {
		t.Fatalf("expected 2 attached chips, got %+v", wbExt(e.s).chips)
	}

	// Remove project chip via ×
	if err := ct.Click("移除 @Alpha 协作项目"); err != nil {
		t.Fatalf("remove project chip: %v", err)
	}
	settle(ct)
	if len(wbExt(e.s).chips) != 1 || wbExt(e.s).chips[0].label != "@architecture.md" {
		t.Fatalf("expected only @architecture.md chip left, got %+v", wbExt(e.s).chips)
	}

	// Close picker, enter prompt, and send -> chips prepended & cleared
	wbExt(e.s).ctxPickerOpen = false
	e.s.setStr("console:input", &e.s.console.inputDraft, "请总结架构重点")
	e.s.invalidate()
	settle(ct)

	if err := ct.Click("发送"); err != nil {
		t.Fatalf("click send: %v", err)
	}
	settle(ct)

	if len(wbExt(e.s).chips) != 0 {
		t.Fatalf("expected chips cleared after send, got %+v", wbExt(e.s).chips)
	}
	if len(e.fake.Prompts) == 0 {
		t.Fatalf("expected prompt sent to fake agent")
	}
	lastPrompt := e.fake.Prompts[len(e.fake.Prompts)-1]
	if !strings.Contains(lastPrompt, "@architecture.md") || !strings.Contains(lastPrompt, "请总结架构重点") {
		t.Fatalf("expected sent prompt to include context chip and message, got: %q", lastPrompt)
	}
}

func TestWorkbenchTurnActionsSettledForkAndRewind(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "第一轮指令"},
		{id: 2, role: roleAgent, text: "第一轮回复正文", done: true},
		{id: 3, role: roleUser, text: "第二轮需要回退的指令"},
		{id: 4, role: roleAgent, text: "第二轮回复正文", done: true},
	}
	e.s.chat.next = 4
	e.s.invalidate()
	settle(ct)

	// 1. Copy user turn #1
	if err := ct.Click("复制轮次 #1 输入"); err != nil {
		t.Fatalf("click user copy: %v", err)
	}
	if e.s.testClipboard != "第一轮指令" {
		t.Fatalf("expected clipboard='第一轮指令', got %q", e.s.testClipboard)
	}

	// 2. Copy AI turn #2
	if err := ct.Click("复制轮次 #2 回复"); err != nil {
		t.Fatalf("click ai copy: %v", err)
	}
	if e.s.testClipboard != "第二轮回复正文" {
		t.Fatalf("expected clipboard='第二轮回复正文', got %q", e.s.testClipboard)
	}

	// 3. Settled bar starts UNCONFIRMED by default: 待确认 -> 已确认 -> 待确认
	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "待确认 · 轮次 #2") {
		t.Fatalf("expected initial Settled bar to default to 待确认 · 轮次 #2, got: %s", joined)
	}
	if err := ct.Click("标记已确认"); err != nil {
		t.Fatalf("click 标记已确认: %v", err)
	}
	settle(ct)
	joined = strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "已确认 · 轮次 #2") {
		t.Fatalf("expected Settled bar to toggle to 已确认 · 轮次 #2, got: %s", joined)
	}
	if err := ct.Click("取消确认"); err != nil {
		t.Fatalf("click 取消确认: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "待确认 · 轮次 #2") {
		t.Fatalf("expected Settled bar toggled back to 待确认 · 轮次 #2")
	}

	// 4. Rewind modal on turn #2 -> truncates msgs before msg id=3 and restores prompt
	if err := ct.Click("回退轮次 #2"); err != nil {
		t.Fatalf("click rewind turn #2: %v", err)
	}
	settle(ct)
	if !wbExt(e.s).rewindModalOpen {
		t.Fatalf("expected rewind confirmation modal open")
	}
	if err := ct.Click("确认回退"); err != nil {
		t.Fatalf("click 确认回退: %v", err)
	}
	settle(ct)

	if wbExt(e.s).rewindModalOpen {
		t.Fatalf("expected rewind modal closed after confirm")
	}
	if len(e.s.chat.msgs) != 2 {
		t.Fatalf("expected 2 messages remaining after rewind before turn #2, got %d", len(e.s.chat.msgs))
	}
	if e.s.console.inputDraft != "第二轮需要回退的指令" {
		t.Fatalf("expected restored prompt in inputDraft, got %q", e.s.console.inputDraft)
	}

	// 5. Fork workbench session at AI turn #1
	prevCount := len(e.s.workbenchSessions())
	if err := ct.Click("从轮次 #1 分叉工作台"); err != nil {
		t.Fatalf("click fork turn #1: %v", err)
	}
	settle(ct)

	if len(e.s.workbenchSessions()) != prevCount+1 {
		t.Fatalf("expected new forked workbench session, got %d (was %d)", len(e.s.workbenchSessions()), prevCount)
	}
	if len(e.s.chat.msgs) != 2 || e.s.chat.msgs[1].text != "第一轮回复正文" {
		t.Fatalf("expected forked session to copy prior 2 messages, got %+v", e.s.chat.msgs)
	}
}

func TestWorkbenchWorklogRealTraceAndThreadDetails(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	// Initialize a real git repo in workspace root with custom branch name
	root := e.s.mem.Root()
	runGit := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		_ = cmd.Run()
	}
	runGit("init")
	runGit("checkout", "-b", "feat/wb-parity")

	tStart := time.Date(2026, 11, 10, 14, 5, 12, 0, time.UTC)
	e.s.trace.turns = []*traceTurn{
		{
			id:    42,
			n:     1,
			start: tStart,
			total: 1400 * time.Millisecond,
			done:  true,
			events: []*traceEvent{
				{id: 1, kind: evTool, name: "run_cmd", status: stOK, start: tStart, dur: 800 * time.Millisecond, args: `{"cmd":"go test ./..."}`, result: "ok agentlite/internal/shell"},
				{id: 2, kind: evTool, name: "read_file", status: stOK, start: tStart.Add(time.Second), dur: 400 * time.Millisecond, args: `{"path":"README.md"}`, result: "# Agent Lite"},
			},
		},
	}
	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "运行测试并读 README", turn: 42},
		{id: 2, role: roleStep, turn: 42, steps: []stepItem{
			{tool: "run_cmd", phase: "tool", doneL: "go test ./...", done: true},
			{tool: "read_file", phase: "search", doneL: "read README.md", done: true},
		}},
		{id: 3, role: roleAgent, text: "全部通过。", done: true, turn: 42},
	}
	e.s.invalidate()
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	if strings.Contains(joined, "4.8s") {
		t.Fatalf("worklog must NOT display hardcoded 4.8s, got: %s", joined)
	}
	for _, want := range []string{"执行用时 1.4s", "执行了 1 条命令，读取了 1 个文件", "go test ./...", "read README.md"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("worklog missing %q in: %s", want, joined)
		}
	}

	// Expand first tool step -> verify real args & result from s.trace
	if err := ct.Click("go test ./..."); err != nil {
		t.Fatalf("click step row: %v", err)
	}
	settle(ct)
	joined = strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "ok agentlite/internal/shell") {
		t.Fatalf("expanded step missing real trace result, got: %s", joined)
	}

	// Open Thread Details popover -> verify live git branch, Sync, Add Script
	if err := ct.Click("线程详情与工作区"); err != nil {
		t.Fatalf("click thread details: %v", err)
	}
	settle(ct)
	joined = strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"Git 分支", "feat/wb-parity", "同步 / 刷新工作区状态", "添加工作台脚本"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Thread Details missing %q in: %s", want, joined)
		}
	}

	// Open Add Workbench Script modal, pick preset, save to workspace
	if err := ct.Click("添加工作台脚本"); err != nil {
		t.Fatalf("click 添加工作台脚本: %v", err)
	}
	settle(ct)
	if err := ct.Click("git status -sb"); err != nil {
		t.Fatalf("click preset script: %v", err)
	}
	if err := ct.Click("保存脚本"); err != nil {
		t.Fatalf("click 保存脚本: %v", err)
	}
	settle(ct)

	raw, err := os.ReadFile(filepath.Join(root, "workbench_scripts.md"))
	if err != nil || !strings.Contains(string(raw), "git status -sb") {
		t.Fatalf("expected workbench_scripts.md saved with preset, err=%v raw=%q", err, string(raw))
	}
}

func TestWorkbenchDiffHunkGapsFileSwitcherAndAnnotations(t *testing.T) {
	// 1. Unit test parseUnifiedDiff hunk gap separator parsing
	sampleDiff := strings.Join([]string{
		"diff --git a/pkg/alpha.go b/pkg/alpha.go",
		"index 1111111..2222222 100644",
		"--- a/pkg/alpha.go",
		"+++ b/pkg/alpha.go",
		"@@ -10,3 +10,4 @@ func a() {",
		" line10",
		"+addedLine11",
		" line12",
		"@@ -40,2 +41,2 @@ func b() {",
		"-oldLine40",
		"+newLine41",
		" line42",
		"diff --git a/pkg/beta.go b/pkg/beta.go",
		"--- a/pkg/beta.go",
		"+++ b/pkg/beta.go",
		"@@ -1,2 +1,3 @@",
		" package pkg",
		"+const Beta = true",
	}, "\n")

	parsed := parseUnifiedDiff(sampleDiff)
	if len(parsed) != 2 {
		t.Fatalf("expected 2 diff files, got %d", len(parsed))
	}
	hasInitialGap, hasMidGap := false, false
	for _, l := range parsed[0].lines {
		if l.kind == "gap" && l.text == "↕ 9 unmodified lines" {
			hasInitialGap = true
		}
		if l.kind == "gap" && strings.HasPrefix(l.text, "↕ ") && strings.Contains(l.text, "unmodified lines") && l.text != "↕ 9 unmodified lines" {
			hasMidGap = true
		}
	}
	if !hasInitialGap || !hasMidGap {
		t.Fatalf("expected initial and mid hunk gap lines, got: %+v", parsed[0].lines)
	}

	// 2. UI test: multi-file switcher chips, Refresh, and Inline Review Annotations
	e, ct := setupWorkbenchTestEnv(t)
	e.s.console.wbRightOpen = true
	e.s.console.wbRightTab = "diff"
	e.s.console.wbDiffCache = parsed
	e.s.invalidate()
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"↕ 9 unmodified lines", "全部 (2)", "alpha.go", "beta.go", "刷新", "+ 添加行内评审批注"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Diff surface missing %q in: %s", want, joined)
		}
	}

	// Switch file chip to beta.go -> hides alpha.go diff body
	if err := ct.Click("beta.go"); err != nil {
		t.Fatalf("click beta.go file switcher chip: %v", err)
	}
	settle(ct)
	if wbExt(e.s).diffSelectedFile != "pkg/beta.go" {
		t.Fatalf("expected diffSelectedFile=pkg/beta.go, got %q", wbExt(e.s).diffSelectedFile)
	}

	// Add inline review annotation
	if err := ct.Click("+ 添加行内评审批注"); err != nil {
		t.Fatalf("click add review note: %v", err)
	}
	e.s.setStr("wb:review-draft", &wbExt(e.s).reviewDraft, "请把 Beta 改为可配置项")
	e.s.invalidate()
	settle(ct)

	if err := ct.Click("保存批注"); err != nil {
		t.Fatalf("click 保存批注: %v", err)
	}
	settle(ct)

	joined = strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "请把 Beta 改为可配置项") || !strings.Contains(joined, "发给工作台 Agent") {
		t.Fatalf("expected saved review note and Send to Agent button, got: %s", joined)
	}

	// Click Send to Agent -> dispatches prompt referencing file and note
	if err := ct.Click("发给工作台 Agent"); err != nil {
		t.Fatalf("click 发给工作台 Agent: %v", err)
	}
	settle(ct)
	if len(e.fake.Prompts) == 0 || !strings.Contains(e.fake.Prompts[len(e.fake.Prompts)-1], "pkg/beta.go") {
		t.Fatalf("expected review note dispatched to agent, got prompts=%v", e.fake.Prompts)
	}
}

func TestWorkbenchFilesGroupingMarkdownPreviewCiteAndTerminalLog(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	root := e.s.mem.Root()
	_ = os.MkdirAll(filepath.Join(root, "docs"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "src"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "docs", "guide.md"), []byte("# Workbench Guide\n\nUse `@` to attach files."), 0o644)
	_ = os.WriteFile(filepath.Join(root, "src", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)

	e.s.console.wbRightOpen = true
	e.s.console.wbRightTab = "files"
	e.s.console.wbTermOpen = true
	defer e.s.closeAllSessionRuntimes()
	e.s.wbAppendLog("info", "custom-terminal-event-123")
	e.s.invalidate()
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"Diff", "Files", "Preview", "Skills", "docs/", "src/", "guide.md", "main.go", "交互终端", "执行日志"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Files/Terminal view missing %q in: %s", want, joined)
		}
	}

	// Switch bottom terminal drawer to 执行日志 tab to verify trace logs & status badge
	if err := ct.Click("执行日志"); err != nil {
		t.Fatalf("click 执行日志 tab: %v", err)
	}
	settle(ct)
	joined = strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"空闲 · 就绪", "custom-terminal-event-123"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Trace logs tab missing %q in: %s", want, joined)
		}
	}

	// Click docs/guide.md -> opens Markdown Preview with viewer badge + @ 引用到工作台
	if err := ct.Click("docs/guide.md"); err != nil {
		t.Fatalf("click docs/guide.md: %v", err)
	}
	settle(ct)
	joined = strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"Markdown Viewer", "Workbench Guide", "@ 引用到工作台"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Markdown preview missing %q in: %s", want, joined)
		}
	}

	// Click @ 引用到工作台 -> adds file chip to workbench composer
	if err := ct.Click("@ 引用到工作台"); err != nil {
		t.Fatalf("click @ 引用到工作台: %v", err)
	}
	settle(ct)
	if len(wbExt(e.s).chips) != 1 || wbExt(e.s).chips[0].value != filepath.Join("docs", "guide.md") {
		t.Fatalf("expected docs/guide.md chip attached, got %+v", wbExt(e.s).chips)
	}

	// Terminal running status & Clear button
	e.s.chat.running = true
	e.s.chat.tool = "git_diff"
	e.s.invalidate()
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "运行中 · git_diff") {
		t.Fatalf("expected running status badge in terminal drawer")
	}
	e.s.chat.running = false
	e.s.invalidate()
	settle(ct)

	if err := ct.Click("清空日志"); err != nil {
		t.Fatalf("click 清空日志: %v", err)
	}
	settle(ct)
	joined = strings.Join(ct.Texts(), " | ")
	if strings.Contains(joined, "custom-terminal-event-123") || !strings.Contains(joined, "等待新的工作台事件") {
		t.Fatalf("expected terminal log cleared, got: %s", joined)
	}
}

func TestWorkbenchLiveEventsAndSessionRestoreRenderT3Worklog(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	// 1. Simulate a REAL live pi-go event stream: user prompt -> ThinkDelta -> bash ToolStart/ToolEnd -> read ToolStart/ToolEnd -> TextDelta -> TurnDone
	e.s.traceBegin("检查仓库状态并阅读 console.go", "")
	e.s.addMsg(&message{role: roleUser, text: "检查仓库状态并阅读 console.go", done: true})
	e.s.chat.running = true
	e.s.turnStart = time.Now().Add(-1500 * time.Millisecond)

	e.s.applyEvent(agent.Event{Kind: agent.ThinkDelta, Text: "First check git status and inspect console.go topbar."})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "bash", ToolID: "tc-1", Args: `{"command":"git status -sb"}`})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "bash", ToolID: "tc-1", Result: "## main...origin/main\n M app/internal/shell/console.go"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "read", ToolID: "tc-2", Args: `{"path":"app/internal/shell/console.go"}`})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "read", ToolID: "tc-2", Result: "package shell\n// Console topbar"})
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "已检查完毕：当前分支为 `main`，`console.go` 已就绪。"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	// Alma-style post-TurnDone auto-collapse: summary trigger & final answer stay visible while steps collapse.
	for _, want := range []string{"执行用时", "3 步", "已检查完毕"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("auto-collapsed T3 worklog missing %q in: %s", want, joined)
		}
	}
	if strings.Contains(joined, "git status -sb") {
		t.Fatalf("expected live T3 worklog to auto-collapse step details on TurnDone, got: %s", joined)
	}

	// Click worklog header -> smoothly expands full thinking & tool step details
	if err := ct.Click("折叠或展开执行步骤"); err != nil {
		t.Fatalf("click worklog toggle to expand: %v", err)
	}
	settle(ct)
	joined = strings.Join(ct.Texts(), " | ")
	for _, want := range []string{
		"执行用时",
		"执行了 1 条命令，读取了 1 个文件 · 1 段思考",
		"First check git status and inspect console.go topbar.",
		"git status -sb",
		"Read internal/shell/console.go",
		"已检查完毕",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expanded T3 worklog missing %q in: %s", want, joined)
		}
	}

	// Click bash command row -> inline stdout expansion must show real command & stdout
	if err := ct.Click("git status -sb"); err != nil {
		t.Fatalf("click bash step row: %v", err)
	}
	settle(ct)
	expanded := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(expanded, "$ git status -sb") || !strings.Contains(expanded, "## main...origin/main") {
		t.Fatalf("expected expanded bash command and stdout, got: %s", expanded)
	}

	// 2. Simulate persisted JSONL session restore via hydrateRestoredMessages
	e.s.chat.msgs = nil
	e.s.console.wbStepOpen = map[string]bool{}
	ts := time.Date(2026, 12, 12, 11, 30, 0, 0, time.UTC).UnixMilli()
	e.s.hydrateRestoredMessages([]agent.SessionMessage{
		{Role: "user", Text: "重启后的历史轮次", Timestamp: ts},
		{
			Role:      "assistant",
			Text:      "历史分析结果已完整恢复。",
			Model:     "deepseek-v4-flash",
			Timestamp: ts + 2200,
			ElapsedMs: 2200,
			Steps: []agent.SessionStep{
				{Kind: "think", Text: "Review restored thinking block for verification.", Timestamp: ts + 100},
				{Kind: "tool", Tool: "bash", ToolID: "r1", Args: `{"command":"go test ./..."}`, Result: "PASS ok 1.1s", DurationMs: 1100, Timestamp: ts + 300},
				{Kind: "tool", Tool: "mcp__lite__project_space", ToolID: "r2", Args: `{"action":"list"}`, Result: `["proj-alpha"]`, DurationMs: 200, Timestamp: ts + 1500},
			},
		},
	})
	e.s.invalidate()
	settle(ct)

	restored := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{
		"执行用时 2.2s",
		"go test ./...",
		"project_space · list",
		"Review restored thinking block for verification.",
		"历史分析结果已完整恢复。",
	} {
		if !strings.Contains(restored, want) {
			t.Fatalf("restored T3 worklog missing %q in: %s", want, restored)
		}
	}
}
