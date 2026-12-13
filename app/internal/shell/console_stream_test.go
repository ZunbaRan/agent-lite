package shell

import (
	"fmt"
	"strings"
	"testing"
	"time"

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

	// 1. Send user message: user bubble appears, staggered Thinking cue appears,
	// and primary action button morphs in-place to Stop.
	e.s.consoleSendIM("帮我梳理一下架构优化方案")
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "帮我梳理一下架构优化方案") {
		t.Fatalf("expected user bubble in ConsoleView, got: %s", joined)
	}
	if !strings.Contains(joined, "正在思考…") {
		t.Fatalf("expected thinking cue while waiting for first token, got: %s", joined)
	}
	if !strings.Contains(joined, "停止") {
		t.Fatalf("expected primary action button to morph to Stop while running, got: %s", joined)
	}

	// 2. First TextDelta mounts the agent streaming bubble and smoothly hands off
	// from Thinking cue to live markdown.Stream.
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "好的，先看核心结论：\n\n"})
	ct.Frame()
	settle(ct)

	afterFirst := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(afterFirst, "好的，先看核心结论") {
		t.Fatalf("expected first streamed chunk to render, got: %s", afterFirst)
	}
	if strings.Contains(afterFirst, "正在思考…") {
		t.Fatalf("expected thinking cue to collapse once answer text starts streaming, got: %s", afterFirst)
	}
	if strings.Contains(afterFirst, "引用回复") {
		t.Fatalf("hover action bar should stay hidden while message is still streaming, got: %s", afterFirst)
	}

	// 3. Subsequent TextDelta chunks MUST drive markdown.Stream reactively via
	// per-message Signal with ZERO full-window s.invalidate() rebuilds!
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
	for _, want := range []string{"原生增量解析", "RichText", "阻尼弹簧跟随", "中文逐字柔光渐入效果"} {
		if !strings.Contains(midTxt, want) {
			t.Fatalf("expected streamed chunk %q to appear reactively, got: %s", want, midTxt)
		}
	}

	// 4. TurnDone settles cleanly: hover actions reveal, Stop morphs back to Send,
	// and ui.Tester has ZERO remaining timers and ZERO idle frame requests!
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(ct)

	finalTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"引用回复", "复制", "发送"} {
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
