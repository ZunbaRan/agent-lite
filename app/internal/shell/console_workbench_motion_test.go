package shell

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/theme"
)

func TestWorkbenchStreamZeroRebuildsForThinkToolsAndTextDeltas(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	// Start a Workbench turn with user prompt.
	e.s.traceBegin("检查并总结 shell 目录", "")
	uMsg := e.s.addMsg(&message{role: roleUser, text: "检查并总结 shell 目录", done: true})
	e.s.markStreamUserMsg(uMsg.id)
	e.s.markWbUserSend()
	e.s.chat.running = true
	e.s.turnStart = time.Now().Add(-500 * time.Millisecond)
	e.s.beginStreamTurn()
	e.s.invalidate()
	settle(ct)

	// 1. Initial ThinkDelta mounts the live roleStep worklog once.
	e.s.applyEvent(agent.Event{Kind: agent.ThinkDelta, Text: "Step 1: inspect files"})
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "Step 1: inspect files") {
		t.Fatalf("expected live thinking step mounted, got: %s", joined)
	}

	// 2. Subsequent ThinkDeltas, ToolStart/ToolEnd on the same turn MUST produce 0 full-window revSig rebuilds!
	revBefore := e.s.revSig().Peek()
	e.s.applyEvent(agent.Event{Kind: agent.ThinkDelta, Text: " and compare console_workbench.go"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "bash", ToolID: "wb-t1", Args: `{"command":"ls -la app/internal/shell"}`})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "bash", ToolID: "wb-t1", Result: "console_workbench.go\nconsole_stream.go"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "read", ToolID: "wb-t2", Args: `{"path":"app/internal/shell/console_stream.go"}`})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "read", ToolID: "wb-t2", Result: "package shell"})
	// Elapsed busy ticker tick must also produce 0 revSig rebuilds.
	e.s.ensureWbLiveTicker()
	e.s.streamBusySig().Set(e.s.streamBusySig().Peek() + 1)
	settle(ct)

	if got := e.s.revSig().Peek(); got != revBefore {
		t.Fatalf("Workbench ThinkDelta/ToolStart/ToolEnd/busyTick triggered full rebuilds: rev %d -> %d", revBefore, got)
	}
	joined = strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"ls -la app/internal/shell", "Read internal/shell/console_stream.go", "执行中"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected reactive live worklog to render %q with 0 full rebuilds, got: %s", want, joined)
		}
	}

	// 3. First TextDelta mounts native markdown.Stream; subsequent TextDeltas & silent show_chips MUST produce 0 revSig rebuilds!
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "结论如下："})
	settle(ct)

	revStream := e.s.revSig().Peek()
	for _, tok := range []string{"\n\n- **流式引擎**：", "已接入原生 `markdown.Stream`；", "\n- **工具步骤**：", "支持 120Hz 折叠展开。"} {
		e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: tok})
	}
	// Trailing show_chips in Workbench must NOT tear down markdown.Stream.
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "show_chips", ToolID: "wb-chips", Args: `{}`})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "show_chips", ToolID: "wb-chips", Result: "ok"})
	settle(ct)

	if got := e.s.revSig().Peek(); got != revStream {
		t.Fatalf("Workbench TextDelta / show_chips triggered full rebuilds: rev %d -> %d", revStream, got)
	}
	joined = strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"结论如下", "markdown.Stream", "支持 120Hz 折叠展开", "ls -la app/internal/shell"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("during active answer streaming, expected %q visible (with worklog still expanded until TurnDone), got: %s", want, joined)
		}
	}
}

func TestWorkbenchWorklogAutoCollapseAndZeroRebuildToggle(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	e.s.traceBegin("运行测试", "")
	e.s.addMsg(&message{role: roleUser, text: "运行测试", done: true})
	e.s.chat.running = true
	e.s.turnStart = time.Now().Add(-2 * time.Second)
	e.s.beginStreamTurn()

	e.s.applyEvent(agent.Event{Kind: agent.ThinkDelta, Text: "Need to run unit tests and verify pass."})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "bash", ToolID: "tc-run", Args: `{"command":"go test ./internal/shell"}`})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "bash", ToolID: "tc-run", Result: "ok agentlite/internal/shell 1.2s"})
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "所有单元测试已通过。"})
	settle(ct)

	// Before TurnDone: worklog stays expanded while answer streams underneath.
	beforeDone := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(beforeDone, "go test ./internal/shell") || !strings.Contains(beforeDone, "所有单元测试已通过") {
		t.Fatalf("expected expanded live worklog + streaming answer before TurnDone, got: %s", beforeDone)
	}

	// TurnDone: auto-collapses worklog smoothly into single-line summary trigger.
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(ct)
	afterDone := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"执行用时", "2 步", "所有单元测试已通过"} {
		if !strings.Contains(afterDone, want) {
			t.Fatalf("expected collapsed summary header and final answer (%q) after TurnDone, got: %s", want, afterDone)
		}
	}
	if strings.Contains(afterDone, "待确认") {
		t.Fatalf("must not render removed 待确认 status strip, got: %s", afterDone)
	}
	if strings.Contains(afterDone, "go test ./internal/shell") {
		t.Fatalf("expected step list collapsed immediately after TurnDone, got: %s", afterDone)
	}
	// Headless safety: worklog rebound signal must remain 0 (no timers spawned when s.panel == nil).
	e.s.wbTriggerWorklogRebound(2)
	for wlID, rSig := range wbExt(e.s).wlReboundY {
		if rSig != nil && rSig.Peek() != 0 {
			t.Fatalf("headless rebound signal for wlID=%d must stay 0, got %v", wlID, rSig.Peek())
		}
	}

	// Clicking summary header expands worklog with 0 full-window revSig rebuilds!
	revBeforeClick := e.s.revSig().Peek()
	if err := ct.Click("折叠或展开执行步骤"); err != nil {
		t.Fatalf("click worklog expand: %v", err)
	}
	settle(ct)
	if got := e.s.revSig().Peek(); got != revBeforeClick {
		t.Fatalf("worklog expand triggered full rebuild: rev %d -> %d", revBeforeClick, got)
	}
	expanded := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(expanded, "go test ./internal/shell") || !strings.Contains(expanded, "Need to run unit tests") {
		t.Fatalf("expected expanded step items after click, got: %s", expanded)
	}

	// Clicking individual step row expands stdout with 0 full-window revSig rebuilds!
	if err := ct.Click("go test ./internal/shell"); err != nil {
		t.Fatalf("click step row: %v", err)
	}
	settle(ct)
	if got := e.s.revSig().Peek(); got != revBeforeClick {
		t.Fatalf("step detail expand triggered full rebuild: rev %d -> %d", revBeforeClick, got)
	}
	stepExpanded := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(stepExpanded, "ok agentlite/internal/shell 1.2s") {
		t.Fatalf("expected stdout visible when step expanded, got: %s", stepExpanded)
	}

	// Clicking summary header again re-collapses cleanly with 0 full-window revSig rebuilds!
	if err := ct.Click("折叠或展开执行步骤"); err != nil {
		t.Fatalf("click worklog collapse: %v", err)
	}
	settle(ct)
	if got := e.s.revSig().Peek(); got != revBeforeClick {
		t.Fatalf("worklog re-collapse triggered full rebuild: rev %d -> %d", revBeforeClick, got)
	}
	recollapsed := strings.Join(ct.Texts(), " | ")
	if strings.Contains(recollapsed, "go test ./internal/shell") {
		t.Fatalf("expected step list hidden after re-collapse, got: %s", recollapsed)
	}
}

func TestWorkbenchBubbleShimmerComposerRingAndSendStopMorphHeadless(t *testing.T) {
	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		t.Run(skin, func(t *testing.T) {
			e, ct := setupWorkbenchTestEnv(t)
			theme.SetSkin(skin)
			e.s.themeSig().Set(theme.Pieces())

			// Type draft and send via Workbench primary Send button.
			e.s.setStr("console:input", &e.s.console.inputDraft, "请帮我重构流式引擎")
			e.s.invalidate()
			settle(ct)

			if err := ct.Click("发送"); err != nil {
				t.Fatalf("click Send (%s): %v", skin, err)
			}
			settle(ct)

			if !e.s.chat.running {
				t.Fatalf("expected s.chat.running=true after send")
			}
			// Primary button morphs cleanly in-place to Stop ("停止") while running.
			joined := strings.Join(ct.Texts(), " | ")
			if !strings.Contains(joined, "停止") || !strings.Contains(joined, "请帮我重构流式引擎") {
				t.Fatalf("expected Stop button and user bubble (%s), got: %s", skin, joined)
			}
			// Headless safety: zero background busy ticker goroutine when s.panel == nil.
			if streamExt(e.s).busyOn {
				t.Fatalf("headless run must NOT spawn busy ticker goroutine")
			}

			// Mid-turn busySig ticks and draft edits while running MUST NOT trigger full rebuilds
			// or break the Stop primary button (P0 #1 anti-flicker guard).
			revRunning := e.s.revSig().Peek()
			e.s.streamBusySig().Set(e.s.streamBusySig().Peek() + 1)
			e.s.strSig("console:input", &e.s.console.inputDraft).Set("追加一条排队消息")
			settle(ct)
			if got := e.s.revSig().Peek(); got != revRunning {
				t.Fatalf("mid-turn busySig/draft update triggered full rebuild (%s): rev %d -> %d", skin, revRunning, got)
			}
			joined = strings.Join(ct.Texts(), " | ")
			if !strings.Contains(joined, "停止") || !strings.Contains(joined, "排队") {
				t.Fatalf("expected Stop + Queue buttons stable mid-turn (%s), got: %s", skin, joined)
			}

			// Click Stop -> instant non-blocking abort and morph back to Send ("发送").
			if err := ct.Click("停止"); err != nil {
				t.Fatalf("click Stop (%s): %v", skin, err)
			}
			settle(ct)
			if e.s.chat.running {
				t.Fatalf("expected s.chat.running=false after Stop")
			}
			joined = strings.Join(ct.Texts(), " | ")
			if !strings.Contains(joined, "发送") {
				t.Fatalf("expected primary button morphed back to Send (%s), got: %s", skin, joined)
			}
		})
	}
}

func TestWorkbenchScrollRebuildImmunityAndMinimapJump(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	var msgs []*message
	id := 0
	for turn := 1; turn <= 12; turn++ {
		id++
		msgs = append(msgs, &message{id: id, role: roleUser, text: fmt.Sprintf("第 %d 轮：检查工作台流式滚动表现", turn), done: true})
		id++
		msgs = append(msgs, &message{
			id:   id,
			role: roleAgent,
			text: fmt.Sprintf("第 %d 轮回复：\n\n这是一段用于撑开滚动高度的多行说明内容，验证 Workbench 在全量重建和流式追加时不会跳回顶部 y=0。\n\n- 要点 A\n- 要点 B", turn),
			done: true,
		})
	}
	e.s.chat.msgs = msgs
	e.s.chat.next = id
	e.s.invalidate()
	settle(ct)

	ext := wbExt(e.s)
	if ext.scrollState == nil {
		t.Fatalf("expected persistent wb scrollState")
	}
	if ext.scrollState.MaxY() <= 100 {
		t.Fatalf("expected scrollable content (MaxY>100), got MaxY=%v", ext.scrollState.MaxY())
	}
	bottomY := ext.scrollState.Y()
	if bottomY < ext.scrollState.MaxY()-20 {
		t.Fatalf("expected sticky bottom scroll initially: y=%v maxY=%v", bottomY, ext.scrollState.MaxY())
	}
	if ext.activeTurnSig == nil || ext.activeTurnSig.Peek() != 12 {
		t.Fatalf("expected activeTurnSig clamped to 12 at bottom, got %v", ext.activeTurnSig)
	}

	// Real-time scroll sync to mid-history updates activeTurnSig with ZERO full rebuilds!
	revBeforeScroll := e.s.revSig().Peek()
	midY := ext.scrollState.MaxY() * 0.45
	ext.stickToBottom = false
	ext.savedScrollY = midY
	ext.lastObservedY = midY
	ext.scrollState.ScrollTo(0, midY)
	settle(ct)

	if got := e.s.revSig().Peek(); got != revBeforeScroll {
		t.Fatalf("scroll sync triggered full rebuild: rev %d -> %d", revBeforeScroll, got)
	}
	midTurn := ext.activeTurnSig.Peek()
	if midTurn <= 1 || midTurn >= 12 {
		t.Fatalf("expected activeTurnSig in middle range (2..11) at midY=%v, got %d", midY, midTurn)
	}

	// Triggering a full rebuild while pinned mid-history MUST stay at savedScrollY and NEVER snap to y=0!
	e.s.invalidate()
	settle(ct)

	if gotY := ext.scrollState.Y(); gotY < midY-30 || gotY > midY+30 {
		t.Fatalf("expected rebuild immunity to preserve midY≈%v without snapping to 0 or bottom, got y=%v", midY, gotY)
	}

	// Turn Minimap click to Turn #6 -> precise ScrollIntoView jump with zero rebuild.
	revBeforeJump := e.s.revSig().Peek()
	if err := ct.Click("Turn #6"); err != nil {
		t.Fatalf("click minimap Turn #6: %v", err)
	}
	settle(ct)
	if got := e.s.revSig().Peek(); got != revBeforeJump {
		t.Fatalf("minimap Turn #6 jump triggered full rebuild: rev %d -> %d", revBeforeJump, got)
	}
	if ext.focusedTurnIdx != 6 || ext.activeTurnSig.Peek() != 6 {
		t.Fatalf("expected focusedTurnIdx=6 and activeTurnSig=6, got focused=%d active=%d", ext.focusedTurnIdx, ext.activeTurnSig.Peek())
	}

	// Turn Minimap click to Turn #1 -> scrolls to top cleanly and updates focusedTurnIdx & activeTurnSig.
	if err := ct.Click("Turn #1"); err != nil {
		t.Fatalf("click minimap Turn #1: %v", err)
	}
	settle(ct)
	if ext.focusedTurnIdx != 1 || ext.activeTurnSig.Peek() != 1 {
		t.Fatalf("expected focusedTurnIdx=1 and activeTurnSig=1, got focused=%d active=%d", ext.focusedTurnIdx, ext.activeTurnSig.Peek())
	}
	if ext.scrollState.Y() > 10 {
		t.Fatalf("expected Turn #1 minimap jump near top, got y=%v", ext.scrollState.Y())
	}

	// Sending a new prompt re-arms sticky auto-scroll and jumps back to bottom.
	e.s.markWbUserSend()
	e.s.invalidate()
	settle(ct)
	if !ext.stickToBottom || ext.scrollState.Y() < ext.scrollState.MaxY()-20 {
		t.Fatalf("expected markWbUserSend to re-arm sticky bottom: stick=%v y=%v maxY=%v", ext.stickToBottom, ext.scrollState.Y(), ext.scrollState.MaxY())
	}
	if ext.activeTurnSig.Peek() != 12 {
		t.Fatalf("expected activeTurnSig=12 at bottom after markWbUserSend, got %d", ext.activeTurnSig.Peek())
	}
}

func TestWorkbenchStaggeredFadeLiveRendererAndSeamlessHandoff(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")

	msg := &message{
		id:   301,
		role: roleAgent,
		text: "### 核心结论\n\n第一段流式输出：",
		done: false,
	}

	var revealed ui.Reader[bool]
	tt := ui.NewTester(func() {
		ui.Themed(e.s.themeSig()).Children(func() {
			ui.Column().Style(style.Width(520)).Children(func() {
				_, revealed = e.s.wbRenderAgentBodyWithFade(msg, true)
			})
		})
	}, 600, 460)

	// Initial frame: first chunk starts native markdown.Stream word/CJK reveal & fade.
	tt.Frame()
	if revealed == nil || revealed.Peek() {
		t.Fatalf("expected revealed=false while initial characters are still fading in")
	}
	if tt.Timers() == 0 && !tt.Animating() {
		t.Fatalf("expected native markdown.Stream reveal timer active while tail fades in")
	}

	revBefore := e.s.revSig().Peek()

	// Stream rich Markdown chunks (bold, inline code, bullet list, fenced Go code block)
	// reactively with ZERO full-window revSig rebuilds!
	chunks := []string{
		"采用 **Staggered Fade-in** 与 `180ms` ease-out。\n\n",
		"- 相邻字符错峰显现，末端形成连续透明度渐变\n",
		"- 零位移、零弹性、零闪烁光标\n\n",
		"```go\nfunc smooth(t float32) float32 {\n\treturn 1 - (1-t)*(1-t)*(1-t)\n}\n```\n",
	}
	for _, ch := range chunks {
		msg.text += ch
		e.s.notifyStreamTextDelta(msg)
		tt.Advance(24 * time.Millisecond)
	}

	if got := e.s.revSig().Peek(); got != revBefore {
		t.Fatalf("Workbench live staggered streaming triggered revSig rebuilds: %d -> %d", revBefore, got)
	}

	// Mark TurnDone while tail characters are still mid-fade:
	// native markdown.Stream finishes revealing & fading the tail smoothly with
	// zero Stream->View teardown swap, then settles to 0 idle frames and 0 timers.
	msg.done = true
	e.s.syncStreamMsgState(msg)
	tt.Advance(16 * time.Millisecond)
	if tt.Timers() == 0 && !tt.Animating() && !revealed.Peek() {
		t.Fatalf("expected remaining tail characters to keep fading smoothly right after TurnDone")
	}

	// Advance past CatchUp (120ms) + Fade (200ms) so all characters reach alpha == 1.
	for range 30 {
		tt.Advance(16 * time.Millisecond)
	}

	if got := e.s.revSig().Peek(); got != revBefore {
		t.Fatalf("fade settle and handoff to static markdown.View must NOT increment revSig: %d -> %d", revBefore, got)
	}
	if !revealed.Peek() {
		t.Fatalf("expected revealed=true once final character reached alpha=1")
	}
	if tt.Animating() || tt.FrameRequested() || tt.Timers() != 0 {
		t.Fatalf("expected 0 idle frames/timers after seamless handoff: animating=%v frameReq=%v timers=%d",
			tt.Animating(), tt.FrameRequested(), tt.Timers())
	}

	joined := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"核心结论", "Staggered Fade-in", "180ms", "相邻字符错峰显现", "func smooth"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q intact after handoff to static markdown.View, got:\n%s", want, joined)
		}
	}
}

func TestWorkbenchStreamingAutoFollowAndUserScrollUpPause(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	// Seed overflowing history so ScrollView is well past viewport height.
	var msgs []*message
	id := 0
	for turn := 1; turn <= 10; turn++ {
		id++
		msgs = append(msgs, &message{id: id, role: roleUser, text: fmt.Sprintf("第 %d 轮：请输出详细分析", turn), done: true})
		id++
		msgs = append(msgs, &message{
			id:   id,
			role: roleAgent,
			text: fmt.Sprintf("第 %d 轮结论：\n\n- 指标 A 正常\n- 指标 B 正常\n- 指标 C 正常", turn),
			done: true,
		})
	}
	e.s.chat.msgs = msgs
	e.s.chat.next = id
	e.s.invalidate()
	settle(ct)

	ext := wbExt(e.s)
	if ext.scrollState.MaxY() < 120 {
		t.Fatalf("expected overflowing workbench ScrollView, got MaxY=%v", ext.scrollState.MaxY())
	}

	// Start a live streaming reply: first token mounts streaming body, subsequent tokens
	// grow content height with ΔrevSig == 0 while auto-scroll stays pinned to bottom.
	e.s.chat.running = true
	e.s.beginStreamTurn()
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "开始工作台流式分析：\n\n"})
	settle(ct)

	revBefore := e.s.revSig().Peek()
	for i := range 8 {
		e.s.applyEvent(agent.Event{
			Kind: agent.TextDelta,
			Text: fmt.Sprintf("- 增量条目 %d：工作台流式输出持续增加内容高度。\n", i+1),
		})
		ct.Frame()
	}
	settle(ct)

	if got := e.s.revSig().Peek(); got != revBefore {
		t.Fatalf("Workbench streaming deltas must NOT increment revSig: %d -> %d", revBefore, got)
	}
	if !ext.stickToBottom || ext.scrollState.MaxY()-ext.scrollState.Y() > 24 {
		t.Fatalf("expected auto-follow pinned at bottom during streaming: stick=%v y=%v maxY=%v",
			ext.stickToBottom, ext.scrollState.Y(), ext.scrollState.MaxY())
	}

	// User scrolls upward to inspect earlier turns -> auto-follow MUST immediately pause!
	ext.scrollState.ScrollTo(0, 40)
	ct.Frame()
	ct.Frame()
	if ext.stickToBottom || (ext.scroller != nil && ext.scroller.following) {
		t.Fatalf("expected user upward scroll to pause auto-follow: stick=%v following=%v y=%v maxY=%v",
			ext.stickToBottom, ext.scroller.following, ext.scrollState.Y(), ext.scrollState.MaxY())
	}

	// Further streaming output MUST NOT yank the user back to bottom!
	for i := range 6 {
		e.s.applyEvent(agent.Event{
			Kind: agent.TextDelta,
			Text: fmt.Sprintf("- 后续条目 %d：用户正在向上翻阅历史，严禁强制拉回底部。\n", i+1),
		})
		ct.Frame()
	}
	settle(ct)
	if yHeld := ext.scrollState.Y(); yHeld > 100 {
		t.Fatalf("expected scroll to remain paused while user reads history, got y=%v (maxY=%v)", yHeld, ext.scrollState.MaxY())
	}

	// Finishing turn and sending a fresh prompt re-arms auto-follow and returns to bottom.
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(ct)
	e.s.markWbUserSend()
	e.s.invalidate()
	settle(ct)
	if !ext.stickToBottom || (ext.scroller != nil && !ext.scroller.following) {
		t.Fatalf("expected markWbUserSend to re-arm auto-follow")
	}
	if ext.scrollState.MaxY()-ext.scrollState.Y() > 24 {
		t.Fatalf("expected new user send to return smoothly to bottom: y=%v maxY=%v",
			ext.scrollState.Y(), ext.scrollState.MaxY())
	}
}

func TestWorkbenchRightPanelClicksZeroCenterRebuild(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)
	e.s.console.wbRightOpen = true
	e.s.console.wbRightTab = "files"
	e.s.invalidate()
	settle(ct)

	revBefore := e.s.revSig().Peek()
	rightRevBefore := e.s.rightRevSig().Peek()

	for _, tabLabel := range []string{"Changes", "Outputs", "Subagents", "Files"} {
		if err := ct.Click(tabLabel); err != nil {
			t.Fatalf("click right tab %q: %v", tabLabel, err)
		}
		settle(ct)
	}

	if got := e.s.revSig().Peek(); got != revBefore {
		t.Fatalf("clicking right-panel tabs must NOT increment global revSig (causes left/center flicker): %d -> %d", revBefore, got)
	}
	if got := e.s.rightRevSig().Peek(); got <= rightRevBefore {
		t.Fatalf("expected rightRevSig to increment on right-panel tab clicks: %d -> %d", rightRevBefore, got)
	}
}

func TestWorkbenchSendPreservesNarrowLayoutAndExplorerWidth(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)
	e.s.console.wbRightOpen = true
	e.s.console.wbRightTab = "files"
	e.s.console.rightWidth.Set(620)
	e.s.invalidate()
	settle(ct)

	ext := wbExt(e.s)
	if ext.lastMainW <= 0 || ext.lastMainW >= 500 {
		t.Fatalf("expected narrow center pane (<500) to be recorded in lastMainW, got %v", ext.lastMainW)
	}
	// Trigger a center-only rebuild (simulating user send / first stream event)
	// and verify neither narrow center layout nor right explorer width resets to 0.
	e.s.chat.running = true
	e.s.invalidate()
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "streaming response"})
	settle(ct)
	if ext.lastMainW <= 0 || ext.lastMainW >= 500 {
		t.Fatalf("lastMainW lost narrow measurement during stream rebuild: %v", ext.lastMainW)
	}
	if ext.lastRightW < 540 {
		t.Fatalf("expected wide right panel width (>=540) preserved in lastRightW, got %v", ext.lastRightW)
	}
}
