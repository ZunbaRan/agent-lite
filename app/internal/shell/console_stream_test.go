package shell

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

func TestConsoleStreamSendRevealAndNoFullRebuild(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	// 1. Send user message: user bubble appears, IM typing indicator ("正在输入…")
	// appears (replacing legacy Thinking cue), and primary action button morphs
	// in-place to Stop.
	e.s.consoleSendIM("帮我梳理一下架构优化方案")
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "帮我梳理一下架构优化方案") {
		t.Fatalf("expected user bubble in ConsoleView, got: %s", joined)
	}
	if !strings.Contains(joined, "正在输入…") {
		t.Fatalf("expected IM typing cue while Bot IM turn runs, got: %s", joined)
	}
	if strings.Contains(joined, "正在思考…") {
		t.Fatalf("Bot IM mode must not show legacy thinking cue, got: %s", joined)
	}
	if !strings.Contains(joined, "停止") {
		t.Fatalf("expected primary action button to morph to Stop while running, got: %s", joined)
	}

	// 2. First TextDelta in Bot IM mode buffers silently behind "正在输入…"
	// without leaking partial streaming text or hover actions.
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "好的，先看核心结论：\n\n"})
	ct.Frame()
	settle(ct)

	afterFirst := strings.Join(ct.Texts(), " | ")
	if strings.Contains(afterFirst, "好的，先看核心结论") {
		t.Fatalf("Bot IM mode must withhold incomplete streaming chunks until message completes, got: %s", afterFirst)
	}
	if !strings.Contains(afterFirst, "正在输入…") {
		t.Fatalf("expected IM typing cue to stay visible while Bot IM reply is still buffering, got: %s", afterFirst)
	}
	if strings.Contains(afterFirst, "正在思考…") {
		t.Fatalf("Bot IM mode must not show legacy thinking cue, got: %s", afterFirst)
	}
	if strings.Contains(afterFirst, "引用回复") {
		t.Fatalf("hover action bar should stay hidden while message is still generating, got: %s", afterFirst)
	}

	// 3. Subsequent TextDelta chunks MUST buffer with ZERO full-window
	// s.invalidate() rebuilds while keeping the IM typing cue active.
	revBefore := e.s.revSig().Peek()
	chunks := []string{
		"1. 使用 **原生增量解析** 与",
		"单段 `RichText` 排版，避免换行跳动；\n",
		"2. 滚动容器采用速度连续的阻尼弹簧跟随；\n",
		"3. 完整支持中文逐字柔光渐入效果。",
	}
	for _, ch := range chunks {
		e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: ch})
		ct.Frame()
	}

	if revAfter := e.s.revSig().Peek(); revAfter != revBefore {
		t.Fatalf("streaming TextDelta must NOT trigger full-window s.invalidate(): rev %d -> %d", revBefore, revAfter)
	}
	midTxt := strings.Join(ct.Texts(), " ")
	if !strings.Contains(midTxt, "正在输入…") {
		t.Fatalf("expected IM typing cue while buffering chunks, got: %s", midTxt)
	}
	for _, withheld := range []string{"原生增量解析", "RichText", "阻尼弹簧跟随", "中文逐字柔光渐入效果"} {
		if strings.Contains(midTxt, withheld) {
			t.Fatalf("Bot IM mode must not render partial chunk %q before completion, got: %s", withheld, midTxt)
		}
	}

	// 3b. Silent trailing show_chips ToolStart/ToolEnd mid-turn MUST NOT
	// trigger s.invalidate() and MUST keep the IM typing cue steady.
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "show_chips"})
	ct.Frame()
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "show_chips"})
	ct.Frame()
	if revChips := e.s.revSig().Peek(); revChips != revBefore {
		t.Fatalf("mid-stream show_chips ToolStart/ToolEnd must NOT trigger s.invalidate(): rev %d -> %d", revBefore, revChips)
	}
	afterChipsTxt := strings.Join(ct.Texts(), " ")
	if strings.Contains(afterChipsTxt, "正在思考…") {
		t.Fatalf("mid-stream show_chips must not flicker Thinking cue back on: %s", afterChipsTxt)
	}
	if !strings.Contains(afterChipsTxt, "正在输入…") {
		t.Fatalf("expected IM typing cue to stay steady across show_chips: %s", afterChipsTxt)
	}

	// 4. TurnDone lands the complete reply as a single bubble: all chunks appear,
	// IM typing cue disappears, hover actions reveal, Stop morphs back to Send,
	// and ui.Tester has ZERO remaining timers and ZERO idle frame requests!
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(ct)

	finalTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(finalTxt, "正在输入…") {
		t.Fatalf("expected IM typing cue to clear after TurnDone, got: %s", finalTxt)
	}
	for _, want := range []string{"好的，先看核心结论", "原生增量解析", "RichText", "阻尼弹簧跟随", "中文逐字柔光渐入效果", "引用回复", "复制", "发送"} {
		if !strings.Contains(finalTxt, want) {
			t.Fatalf("expected %q after TurnDone, got: %s", want, finalTxt)
		}
	}
	if ct.Timers() != 0 {
		t.Fatalf("expected 0 idle timers after TurnDone, got %d", ct.Timers())
	}
	if ct.FrameRequested() {
		t.Fatalf("expected FrameRequested=false once settled after TurnDone")
	}
}

func TestConsoleStreamScrollPreservationAndYieldOnScrollUp(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")

	// Seed a tall thread so ScrollView overflows well past viewport height.
	var msgs []*message
	for i := 1; i <= 14; i++ {
		r := roleUser
		txt := fmt.Sprintf("第 %d 轮问题：请帮我检查模块 %d 的接口性能与日志输出。", i, i)
		if i%2 == 0 {
			r = roleAgent
			txt = fmt.Sprintf("第 %d 轮分析结论：\n\n- 吞吐率稳定在 120fps 目标帧率内\n- 内存分配保持零抖动\n- 已完成第 %d 项核对。", i, i)
		}
		msgs = append(msgs, &message{id: i, role: r, text: txt, done: true, turn: (i + 1) / 2})
	}
	e.s.chat.msgs = msgs
	e.s.chat.next = len(msgs)
	e.s.invalidate()

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 560)
	settle(ct)

	st := streamExt(e.s)
	maxY0 := st.imScrollState.MaxY()
	if maxY0 < 120 {
		t.Fatalf("expected overflowing chat ScrollView (MaxY >= 120), got MaxY=%v", maxY0)
	}
	if y0 := st.imScrollState.Y(); maxY0-y0 > 12 {
		t.Fatalf("expected initial scroll near bottom: y=%v maxY=%v", y0, maxY0)
	}

	// Trigger unrelated full-window rebuilds (e.g. toast) — scroll MUST NOT reset to y=0!
	e.s.consoleToast("状态已同步")
	settle(ct)
	if y1 := st.imScrollState.Y(); y1 < 80 {
		t.Fatalf("ScrollState must preserve position across rebuilds (no y=0 strobe), got y=%v maxY=%v", y1, st.imScrollState.MaxY())
	}

	// Start a streaming reply while pinned to bottom -> scroll follows growth smoothly.
	e.s.chat.running = true
	e.s.beginStreamTurn()
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "开始流式生成第一段长内容。\n\n"})
	settle(ct)
	for i := range 6 {
		e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: fmt.Sprintf("- 增量输出条目 %d：持续追加多行内容以扩展滚动高度。\n", i+1)})
		ct.Frame()
	}
	settle(ct)
	maxYStream := st.imScrollState.MaxY()
	if yStream := st.imScrollState.Y(); maxYStream-yStream > 24 {
		t.Fatalf("expected auto-scroll to stay pinned to bottom while streaming: y=%v maxY=%v", yStream, maxYStream)
	}

	// Simulate user scrolling UP to read history -> stickToBottom must yield!
	st.imScrollState.ScrollTo(0, 40)
	ct.Frame()
	ct.Frame()
	if st.stickToBottom {
		t.Fatalf("expected stickToBottom=false after user scrolls upward (y=%v maxY=%v)", st.imScrollState.Y(), st.imScrollState.MaxY())
	}

	// Further streaming growth must NOT yank the user back to bottom.
	for i := range 5 {
		e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: fmt.Sprintf("- 追加行 %d：用户正在向上翻阅历史记录，不可强行拉回底部。\n", i+1)})
		ct.Frame()
	}
	settle(ct)
	if yHeld := st.imScrollState.Y(); yHeld > 100 {
		t.Fatalf("expected auto-scroll to yield while user reads history, got y=%v (maxY=%v)", yHeld, st.imScrollState.MaxY())
	}

	// Finish turn and send a fresh message -> re-arms stickToBottom and glides to bottom!
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(ct)
	e.s.consoleSendIM("回到最底部开始下一轮对话")
	settle(ct)
	if !st.stickToBottom {
		t.Fatalf("expected stickToBottom re-armed on user send")
	}
	if maxYEnd := st.imScrollState.MaxY(); maxYEnd-st.imScrollState.Y() > 24 {
		t.Fatalf("expected sending a new message to scroll back to bottom: y=%v maxY=%v", st.imScrollState.Y(), maxYEnd)
	}
}

func TestConsoleStreamStopActiveTurnSettlesCleanly(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")

	ans := make(chan bool, 1)
	cf := &confirmCard{
		req:    mcpserver.ConfirmRequest{Title: "执行本地脚本", Verb: "运行命令"},
		answer: ans,
		state:  confirmPending,
	}
	e.s.chat.running = true
	e.s.beginStreamTurn()
	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "帮我运行检查", done: true, turn: 1},
		{id: 2, role: roleAgent, text: "正在准备执行检查步骤…", done: false, turn: 1},
		{id: 3, role: roleCard, confirm: cf, done: true, turn: 1},
	}
	e.s.chat.next = 3
	e.s.invalidate()

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	if err := ct.Click("停止"); err != nil {
		t.Fatalf("click Stop button: %v", err)
	}
	settle(ct)

	select {
	case ok := <-ans:
		if ok {
			t.Fatalf("expected pending confirm to be declined on Stop")
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatalf("stopActiveTurn must unblock pending confirm gate immediately")
	}

	if e.s.chat.running {
		t.Fatalf("expected s.chat.running=false after Stop")
	}
	if !e.s.chat.msgs[1].done {
		t.Fatalf("expected streaming agent bubble marked done after Stop")
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "正在准备执行检查步骤") {
		t.Fatalf("expected partial agent output to remain visible after Stop")
	}
	if ct.Timers() != 0 || ct.FrameRequested() {
		t.Fatalf("expected clean settle after Stop: timers=%d frameReq=%v", ct.Timers(), ct.FrameRequested())
	}
}

func TestConsoleViewRendersRoleCardInline(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")

	manualCard := &card.Card{
		Title: "我的完整能力说明书",
		Tone:  "slate",
		Blocks: []card.Block{
			{
				Type: "tabs",
				Tabs: []card.TabPane{
					{
						Label: "日常",
						Text:  "管理待办、日程、提醒与灵感碎片",
						Pairs: [][2]string{{"待办管理", "支持创建、完成与优先级整理"}},
					},
					{
						Label: "动手",
						Text:  "代码与文档执行",
						Items: []card.Item{{Title: "读写本地项目文件", Meta: "支持工作台模式"}},
					},
					{
						Label: "桌面",
						Text:  "支持 AppShot 前台窗口上下文采集",
					},
					{
						Label: "联网与后台",
						Text:  "支持后台定时任务与网页检索",
					},
					{
						Label: "协作与扩展",
						Text:  "支持局域网 A2A 同事协作与自定义技能",
					},
					{
						Label: "底线",
						Text:  "绝不擅自读取剪贴板历史或外泄密钥",
						Pairs: [][2]string{{"安全红线", "所有敏感操作需用户确认"}},
					},
				},
			},
		},
	}

	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "你能帮我做什么？", done: true, turn: 1},
		{id: 2, role: roleCard, card: manualCard, done: true, turn: 1},
	}
	e.s.chat.next = 2
	e.s.invalidate()

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	// Full card must render expanded inline inside ConsoleView (NOT title-only stub!).
	txt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{
		"我的完整能力说明书",
		"日常", "动手", "桌面", "联网与后台", "协作与扩展", "底线",
		"管理待办、日程、提醒与灵感碎片",
		"待办管理",
	} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected inline roleCard to render %q in ConsoleView, got: %s", want, txt)
		}
	}

	// Switch to tab 2 ("动手") inline.
	if err := ct.Click("动手"); err != nil {
		t.Fatalf("click tab 动手: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "读写本地项目文件") {
		t.Fatalf("expected tab 2 content after clicking 动手, got: %s", strings.Join(ct.Texts(), " | "))
	}

	// Switch to tab 6 ("底线") inline.
	if err := ct.Click("底线"); err != nil {
		t.Fatalf("click tab 底线: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "绝不擅自读取剪贴板历史或外泄密钥") {
		t.Fatalf("expected tab 6 content after clicking 底线, got: %s", strings.Join(ct.Texts(), " | "))
	}

	// Collapse and re-expand inline card.
	if err := ct.Click("收起"); err != nil {
		t.Fatalf("click collapse card: %v", err)
	}
	settle(ct)
	if strings.Contains(strings.Join(ct.Texts(), " | "), "绝不擅自读取剪贴板历史或外泄密钥") {
		t.Fatalf("expected collapsed card body hidden")
	}
	if err := ct.Click("展开"); err != nil {
		t.Fatalf("click expand card: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "绝不擅自读取剪贴板历史或外泄密钥") {
		t.Fatalf("expected re-expanded card to preserve active tab 6 content")
	}

	if ct.Timers() != 0 || ct.FrameRequested() {
		t.Fatalf("expected clean settle with inline roleCard: timers=%d frameReq=%v", ct.Timers(), ct.FrameRequested())
	}
}

func TestConsoleStreamRebuildZeroScrollReset(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")

	// Seed a tall scrollable history (ih >> sh) ending with an inline multi-tab card.
	var msgs []*message
	for i := 1; i <= 18; i++ {
		r := roleUser
		txt := fmt.Sprintf("历史消息 %d：请确认构建流水线与测试覆盖率。", i)
		if i%2 == 0 {
			r = roleAgent
			txt = fmt.Sprintf("历史回复 %d：\n\n- 单元测试 100%% 通过\n- 零帧丢失与零内存泄漏\n- 已归档至发布检查单。", i)
		}
		msgs = append(msgs, &message{id: i, role: r, text: txt, done: true, turn: (i + 1) / 2})
	}
	tabCard := &card.Card{
		Title: "构建诊断卡片",
		Tone:  "slate",
		Blocks: []card.Block{{
			Type: "tabs",
			Tabs: []card.TabPane{
				{Label: "概览", Text: "所有检查项正常。"},
				{Label: "详情", Text: "详细延迟与帧率统计数据。"},
			},
		}},
	}
	msgs = append(msgs, &message{id: 19, role: roleCard, card: tabCard, done: true, turn: 10})
	e.s.chat.msgs = msgs
	e.s.chat.next = 19
	e.s.invalidate()

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 540)
	settle(ct)

	st := streamExt(e.s)
	assertPinnedAtBottom := func(stage string) {
		t.Helper()
		maxY := st.imScrollState.MaxY()
		y := st.imScrollState.Y()
		if maxY < 200 {
			t.Fatalf("%s: expected overflowing thread (maxY>=200), got maxY=%v", stage, maxY)
		}
		if !st.stickToBottom {
			t.Fatalf("%s: expected stickToBottom=true, got false (y=%v maxY=%v)", stage, y, maxY)
		}
		if maxY-y > 2 {
			t.Fatalf("%s: expected scroll pinned at bottom (maxY-y<=2), got y=%v maxY=%v", stage, y, maxY)
		}
	}

	assertPinnedAtBottom("initial")

	// 1. Click inline card tab (triggers full s.invalidate() ScrollView rebuild) -> stays pinned at bottom!
	if err := ct.Click("详情"); err != nil {
		t.Fatalf("click inline card tab: %v", err)
	}
	settle(ct)
	assertPinnedAtBottom("after inline card tab click")

	// 2. Send user message (triggers s.invalidate()) -> stays pinned at bottom!
	e.s.consoleSendIM("请输出多段详细排查报告")
	settle(ct)
	assertPinnedAtBottom("after send")

	// 3. First TextDelta (firstVisible triggers s.invalidate() ScrollView rebuild!) ->
	// MUST NOT flash y=0 or flip stickToBottom=false!
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "好的，下面是逐项排查结果：\n\n"})
	ct.Frame()
	ct.Frame()
	settle(ct)
	assertPinnedAtBottom("after firstVisible token rebuild")

	// 4. Stream multiple TextDelta chunks growing height without s.invalidate() -> stays pinned at bottom!
	for i := range 8 {
		e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: fmt.Sprintf("- 排查项 %d：滚动状态与帧率曲线持续平稳跟随输出高度增长。\n", i+1)})
		ct.Frame()
	}
	settle(ct)
	assertPinnedAtBottom("after multi-chunk streaming growth")

	// 5. TurnDone (triggers s.invalidate() ScrollView rebuild!) -> stays pinned at bottom!
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	ct.Frame()
	ct.Frame()
	settle(ct)
	assertPinnedAtBottom("after TurnDone rebuild")

	if ct.Timers() != 0 || ct.FrameRequested() {
		t.Fatalf("expected clean settle after rebuild sequence: timers=%d frameReq=%v", ct.Timers(), ct.FrameRequested())
	}
}

func TestConsoleStreamOnMainNoInvAndSessionEventsZeroRebuilds(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")

	// Also create a background session so we verify background TextDelta/ThinkDelta
	// never invalidate the active Console stream either.
	e.s.startSideChat("后台分析会话", "")
	bgID := e.s.sess.activeID
	e.s.switchSession(mainSessionID)

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	// Start a turn in mainSessionID and deliver firstVisible token so markdown.Stream mounts.
	e.s.consoleSendIM("测试 onMainNoInv 零重建流式输出")
	settle(ct)
	e.s.onMainNoInv(func() {
		e.s.applySessionEvent(mainSessionID, agent.Event{Kind: agent.TextDelta, Text: "第一段正文："})
	})
	ct.Frame()
	settle(ct)

	revBefore := e.s.revSig().Peek()
	st := streamExt(e.s)

	// 1. Subsequent TextDelta routed through onMainNoInv + applySessionEvent -> 0 revSig increments!
	for _, chunk := range []string{"持续流式输出 ", "零整窗重建 ", "丝滑 120fps。"} {
		ch := chunk
		e.s.onMainNoInv(func() {
			e.s.applySessionEvent(mainSessionID, agent.Event{Kind: agent.TextDelta, Text: ch})
		})
		ct.Frame()
	}

	// 2. Busy elapsed-timer tick via onMainNoInv -> 0 revSig increments!
	e.s.onMainNoInv(func() {
		st.busySig.Set(st.busySig.Peek() + 1)
	})
	ct.Frame()

	// 3. Background session ThinkDelta & TextDelta via onMainNoInv -> 0 revSig increments!
	e.s.onMainNoInv(func() {
		e.s.applySessionEvent(bgID, agent.Event{Kind: agent.ThinkDelta, Text: "后台思考中"})
		e.s.applySessionEvent(bgID, agent.Event{Kind: agent.TextDelta, Text: "后台输出中"})
	})
	ct.Frame()

	if revAfter := e.s.revSig().Peek(); revAfter != revBefore {
		t.Fatalf("onMainNoInv streaming/busy/background deltas must NOT increment revSig: %d -> %d", revBefore, revAfter)
	}
	// Bot IM mode keeps partial chunks hidden behind "正在输入…" until TurnDone.
	joined := strings.Join(ct.Texts(), " ")
	if !strings.Contains(joined, "正在输入…") {
		t.Fatalf("expected IM typing cue while Bot IM turn buffers via onMainNoInv, got: %s", joined)
	}
	for _, withheld := range []string{"第一段正文", "持续流式输出", "零整窗重建", "丝滑 120fps"} {
		if strings.Contains(joined, withheld) {
			t.Fatalf("Bot IM mode must not render partial chunk %q before TurnDone, got: %s", withheld, joined)
		}
	}

	// 4. Background TurnDone DOES invalidate so sidebar unread badge updates.
	e.s.onMainNoInv(func() {
		e.s.applySessionEvent(bgID, agent.Event{Kind: agent.TurnDone})
	})
	ct.Frame()
	if e.s.revSig().Peek() <= revBefore {
		t.Fatalf("expected background TurnDone to trigger s.invalidate() for sidebar badge update")
	}

	// Finish active turn cleanly -> complete Bot IM reply lands atomically.
	e.s.applySessionEvent(mainSessionID, agent.Event{Kind: agent.TurnDone})
	settle(ct)
	finalJoined := strings.Join(ct.Texts(), " ")
	for _, want := range []string{"第一段正文", "持续流式输出", "零整窗重建", "丝滑 120fps"} {
		if !strings.Contains(finalJoined, want) {
			t.Fatalf("expected complete reply chunk %q in ConsoleView after TurnDone, got: %s", want, finalJoined)
		}
	}
	if strings.Contains(finalJoined, "正在输入…") {
		t.Fatalf("expected IM typing cue cleared after TurnDone, got: %s", finalJoined)
	}
	// At rest, zero continuous animation frames are requested (at most 1 sleeping Bot mascot blink wake-up timer).
	if ct.Timers() > 1 || ct.FrameRequested() {
		t.Fatalf("expected clean settle: timers=%d frameReq=%v", ct.Timers(), ct.FrameRequested())
	}
}

func TestConsoleStreamUserShimmerComposerSheenAndSharedWbHelpers(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		theme.SetSkin(skin)
		e := seedConsoleChatEnv(t)
		e.s.ShowConsole("test")

		st := streamExt(e.s)
		st.stickToBottom = false
		st.forceScroll = false

		// 1. markStreamUserMsg sets shimmer pending + re-arms sticky scroll.
		e.s.markStreamUserMsg(42)
		if !st.shimmerPending[42] {
			t.Fatalf("[%s] expected shimmerPending[42]=true", skin)
		}
		if !st.stickToBottom || !st.forceScroll {
			t.Fatalf("[%s] expected markStreamUserMsg to re-arm stickToBottom & forceScroll", skin)
		}

		// 2. Shared Workbench markdown options cache per skin and use headless AtOnce reveal.
		wbOpts := e.s.wbStreamMarkdownOpts()
		if wbOpts == nil || wbOpts.Reveal == nil || wbOpts.Reveal.Fade >= 0 {
			t.Fatalf("[%s] expected headless wbStreamMarkdownOpts with Fade < 0, got %+v", skin, wbOpts)
		}
		if wbOpts != e.s.wbStreamMarkdownOpts() {
			t.Fatalf("[%s] expected wbStreamMarkdownOpts to reuse cached *markdown.Options per skin", skin)
		}

		// 3. Render shared streaming helper + composer sheen (radius 20 & 28) + user shimmer
		// in a headless ui.Tester and verify reactive updates produce 0 revSig rebuilds & 0 idle frames.
		streamMsg := &message{id: 77, role: roleAgent, text: "工作台流式初段", done: false}
		stepCount := 1
		tt := ui.NewTester(func() {
			ui.Themed(e.s.themeSig()).Children(func() {
				ui.Column().Children(func() {
					ui.Box().Style(style.Width(320), style.Height(48)).Children(func() {
						e.s.consoleRenderUserBubbleShimmer(42, 20, 20, 6, 20)
					})
					e.s.consoleRenderAgentBubbleBodyWithOpts(streamMsg, e.s.wbStreamMarkdownOpts())
					ui.Text(func() string {
						_ = e.s.wbStepsSig().Get()
						return fmt.Sprintf("steps:%d", stepCount)
					})
					ui.Box().Style(style.Width(400), style.Height(44)).Children(func() {
						e.s.consoleComposerSheen(20)
					})
				})
			})
		}, 600, 400)
		settle(tt)

		revBefore := e.s.revSig().Peek()

		// Toggle running via notifyStreamRunStateChange -> 0 revSig increments, 0 timers.
		e.s.chat.running = true
		e.s.notifyStreamRunStateChange()
		tt.Frame()

		// Push WB step & text deltas reactively -> 0 revSig increments!
		stepCount = 2
		e.s.notifyWbStepsChange()
		streamMsg.text += " + 增量工作台正文"
		e.s.notifyStreamTextDelta(streamMsg)
		tt.Frame()

		if revAfter := e.s.revSig().Peek(); revAfter != revBefore {
			t.Fatalf("[%s] shared reactive helpers must NOT increment revSig: %d -> %d", skin, revBefore, revAfter)
		}
		joined := strings.Join(tt.Texts(), " | ")
		if !strings.Contains(joined, "增量工作台正文") || !strings.Contains(joined, "steps:2") {
			t.Fatalf("[%s] expected reactive WB stream + step update, got: %s", skin, joined)
		}

		// Finish turn reactively -> 0 timers, 0 idle frames.
		e.s.chat.running = false
		streamMsg.done = true
		e.s.syncStreamMsgState(streamMsg)
		e.s.notifyStreamRunStateChange()
		settle(tt)

		if tt.Timers() != 0 || tt.FrameRequested() {
			t.Fatalf("[%s] expected 0 timers and 0 idle frames in headless mode: timers=%d frameReq=%v", skin, tt.Timers(), tt.FrameRequested())
		}
	}
}

func TestConsoleStreamMonotonicGlowAngleSurvivesMidTurnRebuilds(t *testing.T) {
	e := seedConsoleChatEnv(t)
	st := streamExt(e.s)

	// Before turn begins, glow anchor is zero -> 0 degrees.
	if deg := st.streamGlowAngleDeg(time.Now()); deg != 0 {
		t.Fatalf("expected 0 deg when idle, got %v", deg)
	}

	// Start turn: anchor is set and isFreshStreamTurn() is true.
	e.s.chat.running = true
	e.s.beginStreamTurn()
	if st.turnGlowStart.IsZero() {
		t.Fatalf("expected turnGlowStart set on beginStreamTurn")
	}
	if !e.s.isFreshStreamTurn() {
		t.Fatalf("expected isFreshStreamTurn=true immediately after beginStreamTurn")
	}

	// Simulate mid-turn elapsed time (625ms = quarter revolution = 90 deg, 1250ms = 180 deg).
	base := time.Now().Add(-625 * time.Millisecond)
	st.turnGlowStart = base
	if e.s.isFreshStreamTurn() {
		t.Fatalf("expected isFreshStreamTurn=false after >200ms (prevents mid-turn opacity blink)")
	}
	d1 := st.streamGlowAngleDeg(base.Add(625 * time.Millisecond))
	d2 := st.streamGlowAngleDeg(base.Add(1250 * time.Millisecond))
	d3 := st.streamGlowAngleDeg(base.Add(2500 * time.Millisecond))
	if d1 < 89.5 || d1 > 90.5 {
		t.Fatalf("expected ~90 deg at 625ms, got %v", d1)
	}
	if d2 < 179.5 || d2 > 180.5 {
		t.Fatalf("expected ~180 deg at 1250ms, got %v", d2)
	}
	if d3 > 0.5 {
		t.Fatalf("expected wrap to ~0 deg at 2500ms, got %v", d3)
	}

	// Mid-turn notifyStreamRunStateChange MUST NOT reset turnGlowStart!
	e.s.notifyStreamRunStateChange()
	if !st.turnGlowStart.Equal(base) {
		t.Fatalf("mid-turn notifyStreamRunStateChange must preserve turnGlowStart")
	}

	// TurnDone clears turnGlowStart cleanly.
	e.s.chat.running = false
	e.s.notifyStreamTurnDone()
	if !st.turnGlowStart.IsZero() {
		t.Fatalf("expected turnGlowStart cleared on notifyStreamTurnDone")
	}
}

func TestShimmerAndJellyKeyframesNeverPanicAcrossAllElapsed(t *testing.T) {
	// Exhaustively sweep every millisecond + critical sub-millisecond boundary
	// values (especially 60..70ms which previously caused crash.log panic
	// "ui: keyframe times must strictly increase").
	samples := make([]time.Duration, 0, 960)
	samples = append(samples, -5*time.Millisecond, 0, 500*time.Microsecond)
	for ms := 1; ms <= 900; ms++ {
		samples = append(samples, time.Duration(ms)*time.Millisecond)
	}
	samples = append(samples,
		79*time.Millisecond+900*time.Microsecond,
		80*time.Millisecond+500*time.Microsecond,
		89*time.Millisecond+999*time.Microsecond,
		90*time.Millisecond+1*time.Microsecond,
		179*time.Millisecond+999*time.Microsecond,
		539*time.Millisecond+999*time.Microsecond,
		729*time.Millisecond+999*time.Microsecond,
		869*time.Millisecond+999*time.Microsecond,
	)

	assertStrictlyIncreasing := func(name string, elapsed time.Duration, frames []ui.Keyframe) {
		t.Helper()
		if len(frames) < 2 {
			t.Fatalf("%s at elapsed=%v returned <2 frames: %+v", name, elapsed, frames)
		}
		if frames[0].At != 0 {
			t.Fatalf("%s at elapsed=%v first frame At=%v, want 0", name, elapsed, frames[0].At)
		}
		for i := 1; i < len(frames); i++ {
			if frames[i].At <= frames[i-1].At {
				t.Fatalf("%s at elapsed=%v non-increasing keyframe[%d].At=%v <= keyframe[%d].At=%v",
					name, elapsed, i, frames[i].At, i-1, frames[i-1].At)
			}
		}
	}

	for _, elapsed := range samples {
		if xf, of, ok := buildUserBubbleShimmerFrames(elapsed); ok {
			assertStrictlyIncreasing("shimmer.x", elapsed, xf)
			assertStrictlyIncreasing("shimmer.op", elapsed, of)
		} else if elapsed < shimmerTotal {
			t.Fatalf("expected shimmer active at elapsed=%v", elapsed)
		}

		if sx, sy, ty, ok := buildTurnJellyFrames(elapsed); ok {
			assertStrictlyIncreasing("jelly.sx", elapsed, sx)
			assertStrictlyIncreasing("jelly.sy", elapsed, sy)
			assertStrictlyIncreasing("jelly.y", elapsed, ty)
		} else if elapsed < jellyTotal {
			t.Fatalf("expected jelly active at elapsed=%v", elapsed)
		}
	}

	// Verify safeKeyframes inside a real MyGo ui.Tester never panics even on
	// adversarial degenerate inputs AND at the exact historical crash offset (63ms).
	tt := ui.NewTester(func() {
		xf, of, _ := buildUserBubbleShimmerFrames(63 * time.Millisecond)
		_ = safeKeyframes(xf)
		_ = safeKeyframes(of, ui.KeyframeOptions{NonMotion: true})

		sx, sy, ty, _ := buildTurnJellyFrames(90 * time.Millisecond)
		_ = safeKeyframes(sx)
		_ = safeKeyframes(sy)
		_ = safeKeyframes(ty)

		// Adversarial duplicate-zero and unsorted timestamps must fall back safely.
		dup := safeKeyframes([]ui.Keyframe{{At: 0, Value: 1}, {At: 0, Value: 2}})
		if dup.Get() != 2 {
			t.Errorf("expected degenerate safeKeyframes fallback=2, got %v", dup.Get())
		}
	}, 200, 120)
	settle(tt)
}

func TestConsoleUserBubbleCopyAndTurnJelly(t *testing.T) {
	e := seedConsoleChatEnv(t)
	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "帮我检查一下合同第8条", done: true, turn: 1},
		{id: 2, role: roleAgent, text: "已检查完成，核心条款清晰。", done: false, turn: 1},
	}
	e.s.chat.next = 2
	e.s.chat.running = true
	e.s.beginStreamTurn()

	// Complete the turn -> must arm jellyPending[2] for the finished assistant bubble.
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	st := streamExt(e.s)
	if !st.jellyPending[2] {
		t.Fatalf("expected TurnDone to arm jellyPending[2] for completed assistant bubble")
	}

	// Render Console IM Chat and verify user bubble copy button exists and works.
	ct := ui.NewTester(e.s.ConsoleView, 1180, 760)
	settle(ct)
	if err := ct.Click("复制消息"); err != nil {
		t.Fatalf("expected hover copy button on user message bubble: %v", err)
	}
	settle(ct)
	if !strings.Contains(e.s.console.toastMsg, "复制") && !strings.Contains(e.s.console.toastMsg, "Copied") {
		t.Fatalf("expected copy toast after clicking user copy button, got %q", e.s.console.toastMsg)
	}
}

func TestMidLoopAgentMessagesRenderVisiblyInIMChatAndPanel(t *testing.T) {
	e := seedConsoleChatEnv(t)
	e.s.send("你当前上下文缓存率有多少", "console")
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "我查一下手头有没有记录当前的上下文占用或缓存数据。"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "bash", ToolID: "t1"})

	// While tool is still running, the mid-loop message MUST already render in
	// BOTH Console IM Chat and L2 Floating Panel (never blink out!).
	ct := ui.NewTester(e.s.ConsoleView, 1180, 760)
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), "\n"), "我查一下手头有没有记录当前的上下文占用或缓存数据") {
		t.Fatalf("expected mid-loop commentary visible in Console IM Chat while tool runs")
	}
	pt := ui.NewTester(e.s.PanelView, 420, 620)
	settle(pt)
	if !strings.Contains(strings.Join(pt.Texts(), "\n"), "我查一下手头有没有记录当前的上下文占用或缓存数据") {
		t.Fatalf("expected mid-loop commentary visible in L2 Chat Panel while tool runs")
	}

	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "bash", ToolID: "t1", Result: "48.4%"})
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "目前最近一轮的上下文缓存命中率是 48.4%。"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	// After TurnDone, BOTH the mid-loop commentary and final answer remain visible.
	settle(ct)
	imText := strings.Join(ct.Texts(), "\n")
	if !strings.Contains(imText, "我查一下手头有没有记录") || !strings.Contains(imText, "48.4%") {
		t.Fatalf("expected both mid-loop message and final answer in Console IM Chat after TurnDone, got:\n%s", imText)
	}
	settle(pt)
	panelText := strings.Join(pt.Texts(), "\n")
	if !strings.Contains(panelText, "我查一下手头有没有记录") || !strings.Contains(panelText, "48.4%") {
		t.Fatalf("expected both mid-loop message and final answer in L2 Panel after TurnDone, got:\n%s", panelText)
	}
}

func TestConsoleStreamWbStaggerFadeCurveMonotonicAndOverlap(t *testing.T) {
	// 1. Verify cubic ease-out curve 1 - (1-t)^3: strictly monotonic, ease-out concave, zero overshoot.
	if got := wbEaseOutCubic(0); got != 0 {
		t.Fatalf("expected wbEaseOutCubic(0)=0, got %v", got)
	}
	if got := wbEaseOutCubic(1); got != 1 {
		t.Fatalf("expected wbEaseOutCubic(1)=1, got %v", got)
	}
	if got := wbEaseOutCubic(0.5); math.Abs(float64(got-0.875)) > 1e-5 {
		t.Fatalf("expected wbEaseOutCubic(0.5)=0.875, got %v", got)
	}
	prev := float32(0)
	for i := 1; i <= 100; i++ {
		u := float32(i) / 100
		v := wbEaseOutCubic(u)
		if v < prev || v > 1 {
			t.Fatalf("wbEaseOutCubic(%v)=%v violated monotonicity/bounds (prev=%v)", u, v, prev)
		}
		if i > 0 && i < 100 && v <= u {
			t.Fatalf("expected ease-out concavity wbEaseOutCubic(%v)=%v > %v", u, v, u)
		}
		prev = v
	}

	// 2. Verify staggered per-character birth timestamps (5-15ms spacing, >=90% overlap across 180ms fade).
	t0 := time.Unix(1700000000, 0)
	rev := newWbStaggerReveal(true)
	sample := "流式淡入效果ABC"
	rev.Ingest(sample, t0)

	if len(rev.marks) < 6 {
		t.Fatalf("expected per-character staggered marks for %q, got %d marks", sample, len(rev.marks))
	}
	for i := 1; i < len(rev.marks); i++ {
		gap := rev.marks[i].bornAt.Sub(rev.marks[i-1].bornAt)
		if gap < wbRevealStaggerMin || gap > 15*time.Millisecond {
			t.Fatalf("expected adjacent character stagger in [5ms, 15ms], got %v at mark %d", gap, i)
		}
		overlap := float64(wbRevealFadeDuration-gap) / float64(wbRevealFadeDuration)
		if overlap < 0.90 {
			t.Fatalf("expected >=90%% fade overlap between adjacent chars, got %.2f%%", overlap*100)
		}
	}

	// 3. Verify left-to-right translucent gradient at mid-fade (t0 + 50ms) and monotonic convergence to 1.0.
	var offs []int
	for pos := 0; pos < len(sample); {
		_, sz := utf8.DecodeRuneInString(sample[pos:])
		offs = append(offs, pos)
		pos += sz
	}
	tMid := t0.Add(50 * time.Millisecond)
	aFirst := rev.AlphaAt(offs[0], tMid)
	aMid := rev.AlphaAt(offs[len(offs)/2], tMid)
	aLast := rev.AlphaAt(offs[len(offs)-1], tMid)
	if !(aFirst > aMid && aMid > aLast && aFirst < 1 && aLast >= 0) {
		t.Fatalf("expected smooth left-to-right gradient at +50ms: first=%v mid=%v last=%v", aFirst, aMid, aLast)
	}

	// Every rune must fade monotonically from 0 -> 1 over ~180ms without dip or overshoot.
	for idx, off := range offs {
		prevA := float32(-1)
		for ms := 0; ms <= 320; ms += 10 {
			a := rev.AlphaAt(off, t0.Add(time.Duration(ms)*time.Millisecond))
			if a < 0 || a > 1 {
				t.Fatalf("rune %d alpha out of [0,1] at %dms: %v", idx, ms, a)
			}
			if a < prevA {
				t.Fatalf("rune %d alpha regressed at %dms: %v -> %v", idx, ms, prevA, a)
			}
			prevA = a
		}
		if prevA != 1 {
			t.Fatalf("rune %d failed to reach alpha=1 by 320ms: got %v", idx, prevA)
		}
	}

	// 4. Verify span builder preserves full UTF-8 text verbatim while splitting fading tail.
	runs := []wbInlineRun{{text: sample, start: 0, end: len(sample), exact: true}}
	spans := wbBuildStaggeredSpans(runs, rev, style.RGB(20, 20, 20), tMid)
	if len(spans) < 3 {
		t.Fatalf("expected multiple staggered spans during mid-fade, got %d", len(spans))
	}
	var rebuilt strings.Builder
	for _, sp := range spans {
		rebuilt.WriteString(sp.Text)
	}
	if rebuilt.String() != sample {
		t.Fatalf("staggered spans altered text: got %q want %q", rebuilt.String(), sample)
	}

	// 5. Prune drops settled marks cleanly and reports IsFading=false.
	tDone := t0.Add(350 * time.Millisecond)
	rev.Prune(tDone)
	if rev.IsFading(tDone) || len(rev.marks) != 0 {
		t.Fatalf("expected all marks pruned after settle: fading=%v marks=%d", rev.IsFading(tDone), len(rev.marks))
	}

	// 6. Huge burst (60 chars at once) stays bounded within wbRevealMaxBacklog (zero runaway lag).
	burst := strings.Repeat("字", 60)
	revBurst := newWbStaggerReveal(true)
	revBurst.Ingest(burst, t0)
	totalSpan := revBurst.lastBornAt.Sub(t0)
	if totalSpan > wbRevealMaxBacklog+15*time.Millisecond {
		t.Fatalf("expected large burst stagger bounded near %v, got %v", wbRevealMaxBacklog, totalSpan)
	}
	if totalSpan < 30*time.Millisecond {
		t.Fatalf("expected large burst to still stagger smoothly (>=30ms), got %v", totalSpan)
	}

	// 7. Rapid back-to-back bursts MUST keep mark timestamps strictly non-decreasing
	// (preventing out-of-order character holes mid-sentence).
	revRapid := newWbStaggerReveal(true)
	src := ""
	for i := range 8 {
		src += "钟离望着窗外，嘴角有了一点不明显的弧度。"
		revRapid.Ingest(src, t0.Add(time.Duration(i*10)*time.Millisecond))
	}
	for i := 1; i < len(revRapid.marks); i++ {
		if revRapid.marks[i].bornAt.Before(revRapid.marks[i-1].bornAt) {
			t.Fatalf("mark %d stepped backward in time: %v < %v", i, revRapid.marks[i].bornAt, revRapid.marks[i-1].bornAt)
		}
	}
}

func TestConsoleStreamWbSmoothScrollerConvergenceAndYield(t *testing.T) {
	// 1. Frame-rate independence (60Hz vs 120Hz), strict monotonicity, and zero overshoot.
	runRate := func(dt time.Duration, frames int) (finalY float32) {
		sc := newWbSmoothScroller()
		sc.Reset(true, 0)
		if !sc.SetTarget(300) {
			t.Fatalf("expected SetTarget(300) to activate scroller")
		}
		cur := float32(0)
		for range frames {
			next, apply, _ := sc.Step(cur, 300, dt)
			if !apply {
				break
			}
			if next < cur {
				t.Fatalf("scroll moved backward during downward follow: %v -> %v", cur, next)
			}
			if next > 300 {
				t.Fatalf("scroll overshot target 300: got %v", next)
			}
			cur = next
		}
		return cur
	}
	y60 := runRate(time.Second/60, 12)  // 200ms at 60Hz
	y120 := runRate(time.Second/120, 24) // 200ms at 120Hz
	if math.Abs(float64(y60-y120)) > 2.0 {
		t.Fatalf("expected frame-rate independent exponential damping (60Hz=%v vs 120Hz=%v)", y60, y120)
	}
	if y60 < 240 || y60 > 290 {
		t.Fatalf("expected ~91%% progress after 200ms (~273px), got %v", y60)
	}

	// 2. Full convergence snaps cleanly to exact target and stops rAF loop (keepGoing=false).
	sc := newWbSmoothScroller()
	sc.Reset(true, 0)
	sc.SetTarget(240)
	cur := float32(0)
	settled := false
	for range 120 {
		next, apply, keep := sc.Step(cur, 240, time.Second/120)
		if apply {
			if next < cur || next > 240 {
				t.Fatalf("invalid step during convergence: %v -> %v", cur, next)
			}
			cur = next
		}
		if !keep {
			settled = true
			break
		}
	}
	if !settled || cur != 240 {
		t.Fatalf("expected clean convergence to 240 with keepGoing=false, got settled=%v cur=%v", settled, cur)
	}

	// 3. Continuous streaming growth tracks smoothly without restarting or overshooting.
	target := float32(240)
	for stepIdx := range 40 {
		if stepIdx%8 == 0 {
			target += 24
			sc.SetTarget(target)
		}
		next, apply, _ := sc.Step(cur, target, time.Second/60)
		if apply {
			if next < cur || next > target {
				t.Fatalf("streaming growth step %d violated bounds: cur=%v next=%v target=%v", stepIdx, cur, next, target)
			}
			cur = next
		}
	}

	// 4. User upward wheel pauses auto-follow immediately.
	if !sc.OnUserWheel(-12) {
		t.Fatalf("expected upward wheel dy=-12 to immediately pause auto-follow")
	}
	if sc.following || sc.active {
		t.Fatalf("expected following=false and active=false after upward wheel")
	}
	if _, apply, keep := sc.Step(cur, target+100, time.Second/60); apply || keep {
		t.Fatalf("expected paused scroller to not move on Step")
	}

	// 5. Re-arm near bottom, then test ObservePosition detecting scrollbar upward drag while active.
	sc.ObservePosition(target-10, target, target-20)
	if !sc.following {
		t.Fatalf("expected scrolling back near bottom to re-arm following=true")
	}
	sc.SetTarget(target + 120)
	next, _, _ := sc.Step(target-10, target+120, time.Second/60)
	if paused := sc.ObservePosition(next-60, target+120, next); !paused || sc.following {
		t.Fatalf("expected ObservePosition to immediately pause on upward drag (paused=%v following=%v)", paused, sc.following)
	}

	// 5b. Gentle 14px upward scroll pauses auto-follow and stays paused (never snaps back down).
	scGentle := newWbSmoothScroller()
	scGentle.Reset(true, 400)
	if paused := scGentle.ObservePosition(386, 400, 400); !paused || scGentle.following {
		t.Fatalf("expected gentle 14px upward scroll to pause auto-follow: paused=%v following=%v", paused, scGentle.following)
	}
	// Staying still at 386 must NOT spuriously re-engage following.
	scGentle.ObservePosition(386, 400, 386)
	if scGentle.following {
		t.Fatalf("expected stationary position 14px from bottom to remain paused")
	}

	// 6. ReEngage on new user send resumes smooth tracking.
	sc.ReEngage(next-60, target+120)
	if !sc.following || !sc.active {
		t.Fatalf("expected ReEngage to resume smooth auto-follow")
	}
}
