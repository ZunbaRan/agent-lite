package shell

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

func TestPanelMotionLiveStreamZeroRebuildsAndStatusLineHandoff(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	pt := ui.NewTester(e.s.PanelView, panelW, panelH)
	settle(pt)

	// 1. Send from Mode 1 Panel: user bubble mounts, sticker-flash-jelly armed,
	// IM "正在输入…" typing indicator shows (no technical "思考中…"), primary
	// button morphs in-place to Stop.
	e.s.send("帮我梳理一下今天的核心推进项", "typed")
	settle(pt)

	var userMsg *message
	for _, m := range e.s.chat.msgs {
		if m.role == roleUser {
			userMsg = m
		}
	}
	if userMsg == nil {
		t.Fatalf("expected user message after send")
	}
	if !streamExt(e.s).shimmerPending[userMsg.id] || !e.s.isBotIMBubbleStickerArmed(userMsg.id) {
		t.Fatalf("expected outgoing user bubble sticker-flash-jelly armed for msg %d", userMsg.id)
	}
	if streamExt(e.s).busyOn {
		t.Fatalf("headless PanelView must NOT spawn busy ticker goroutine")
	}

	joined := strings.Join(pt.Texts(), " | ")
	if !strings.Contains(joined, "帮我梳理一下今天的核心推进项") {
		t.Fatalf("expected user bubble in PanelView, got: %s", joined)
	}
	if !strings.Contains(joined, "正在输入…") {
		t.Fatalf("expected IM typing indicator '正在输入…' while agent prepares reply, got: %s", joined)
	}
	if strings.Contains(joined, "思考中") {
		t.Fatalf("Bot IM PanelView must replace technical '思考中' with '正在输入…', got: %s", joined)
	}
	if !strings.Contains(joined, "停止") {
		t.Fatalf("expected primary action button morphed in-place to Stop, got: %s", joined)
	}

	// 2. While Agent is streaming TextDelta chunks in Bot IM mode, unfinished
	// streaming fragments MUST stay hidden while "正在输入…" remains visible.
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "好的，今天重点有三件事：\n\n"})
	pt.Frame()
	settle(pt)

	afterFirst := strings.Join(pt.Texts(), " | ")
	if strings.Contains(afterFirst, "好的，今天重点有三件事") {
		t.Fatalf("Bot IM PanelView must NOT stream partial unfinished text before completion, got: %s", afterFirst)
	}
	if !strings.Contains(afterFirst, "正在输入…") {
		t.Fatalf("expected '正在输入…' to remain visible while reply is still generating, got: %s", afterFirst)
	}

	// 3. Subsequent TextDelta chunks + silent trailing show_chips MUST NOT
	// trigger full-window revSig rebuilds!
	revBefore := e.s.revSig().Peek()
	chunks := []string{
		"1. 完成 **Mode 1 Bot IM 整条落地**；\n",
		"2. 接入 `ScrollState` 重建免疫与弹簧跟随；\n",
		"3. 验证无头测试零定时器和零空闲帧。",
	}
	for _, ch := range chunks {
		e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: ch})
		pt.Frame()
	}
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "show_chips", ToolID: "c1"})
	pt.Frame()
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "show_chips", ToolID: "c1"})
	pt.Frame()

	if revAfter := e.s.revSig().Peek(); revAfter != revBefore {
		t.Fatalf("Mode 1 streaming TextDelta / silent show_chips must NOT trigger s.invalidate(): rev %d -> %d", revBefore, revAfter)
	}
	midTxt := strings.Join(pt.Texts(), " ")
	if strings.Contains(midTxt, "零定时器和零空闲帧") {
		t.Fatalf("unfinished reply must stay hidden until TurnDone in Bot IM mode, got: %s", midTxt)
	}
	if !strings.Contains(midTxt, "正在输入…") {
		t.Fatalf("expected '正在输入…' to stay visible across mid-turn chunks/show_chips: %s", midTxt)
	}

	// 4. TurnDone pops in the full reply bubble at once with sticker-flash-jelly
	// armed, hides "正在输入…", morphs Stop back to Send, 0 timers, 0 idle frames.
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(pt)

	finalTxt := strings.Join(pt.Texts(), " | ")
	for _, want := range []string{"好的，今天重点有三件事", "Mode 1 Bot IM 整条落地", "ScrollState", "零定时器和零空闲帧", "发送"} {
		if !strings.Contains(finalTxt, want) {
			t.Fatalf("expected %q in PanelView after TurnDone, got: %s", want, finalTxt)
		}
	}
	if strings.Contains(finalTxt, "正在输入…") {
		t.Fatalf("expected '正在输入…' cleared after TurnDone, got: %s", finalTxt)
	}
	var agentMsg *message
	for _, m := range e.s.chat.msgs {
		if m.role == roleAgent {
			agentMsg = m
		}
	}
	if agentMsg == nil || !e.s.isBotIMBubbleStickerArmed(agentMsg.id) {
		t.Fatalf("expected completed Bot IM agent bubble armed for sticker-flash-jelly motion: %+v", agentMsg)
	}
	if pt.Timers() != 0 || pt.FrameRequested() {
		t.Fatalf("expected clean headless settle after TurnDone: timers=%d frameReq=%v", pt.Timers(), pt.FrameRequested())
	}
}

func TestPanelMotionScrollRebuildImmunityAndYieldOnScrollUp(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	var msgs []*message
	for i := 1; i <= 16; i++ {
		r := roleUser
		txt := fmt.Sprintf("第 %d 轮提问：请检查浮动面板滚动稳定性。", i)
		if i%2 == 0 {
			r = roleAgent
			txt = fmt.Sprintf("第 %d 轮结论：\n\n- 滚动状态跨重建保持\n- 绝不闪回顶部 y=0\n- 第 %d 项核对完成。", i, i)
		}
		msgs = append(msgs, &message{id: i, role: r, text: txt, done: true, turn: (i + 1) / 2})
	}
	e.s.chat.msgs = msgs
	e.s.chat.next = len(msgs)
	e.s.invalidate()

	pt := ui.NewTester(e.s.PanelView, panelW, 520)
	settle(pt)

	ps := e.s.panelScroll()
	maxY0 := ps.state.MaxY()
	if maxY0 < 120 {
		t.Fatalf("expected overflowing Panel ScrollView (MaxY >= 120), got MaxY=%v", maxY0)
	}
	if y0 := ps.state.Y(); maxY0-y0 > 12 {
		t.Fatalf("expected Panel initially pinned near bottom: y=%v maxY=%v", y0, maxY0)
	}

	// 1. Unrelated full-window rebuild MUST NOT reset scroll to y=0!
	e.s.invalidate()
	settle(pt)
	if y1 := ps.state.Y(); ps.state.MaxY()-y1 > 12 || y1 < 80 {
		t.Fatalf("Panel ScrollState must stay pinned across rebuilds (no y=0 flash): y=%v maxY=%v", y1, ps.state.MaxY())
	}

	// 2. Live streaming growth while pinned at bottom follows smoothly to bottom.
	e.s.chat.running = true
	e.s.beginStreamTurn()
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "开始流式生成多行回复：\n\n"})
	settle(pt)
	for i := range 6 {
		e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: fmt.Sprintf("- 增量内容 %d：验证浮动面板流式自动跟随。\n", i+1)})
		pt.Frame()
	}
	settle(pt)
	if maxYS := ps.state.MaxY(); maxYS-ps.state.Y() > 24 {
		t.Fatalf("expected Panel auto-scroll to stay pinned while streaming: y=%v maxY=%v", ps.state.Y(), maxYS)
	}

	// 3. User scrolls UP > 56px -> stickToBottom MUST yield!
	ps.state.ScrollTo(0, 36)
	pt.Frame()
	pt.Frame()
	if ps.stickToBottom {
		t.Fatalf("expected stickToBottom=false after user scrolled upward (y=%v maxY=%v)", ps.state.Y(), ps.state.MaxY())
	}

	// Further streaming growth + full rebuild MUST preserve user's scroll position.
	for i := range 5 {
		e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: fmt.Sprintf("- 追加项 %d：用户正在向上翻阅历史，不可强行拉回底部。\n", i+1)})
		pt.Frame()
	}
	e.s.invalidate()
	settle(pt)
	if yHeld := ps.state.Y(); yHeld > 100 || yHeld < 10 {
		t.Fatalf("expected rebuild immunity + upward yield to hold around y=36, got y=%v (maxY=%v)", yHeld, ps.state.MaxY())
	}

	// 4. Finish turn and send a fresh message -> re-arms stickToBottom & returns to bottom!
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(pt)
	e.s.send("回到最底部继续对话", "typed")
	settle(pt)
	if !ps.stickToBottom {
		t.Fatalf("expected stickToBottom re-armed on user send")
	}
	if maxYEnd := ps.state.MaxY(); maxYEnd-ps.state.Y() > 24 {
		t.Fatalf("expected new send to scroll back to bottom: y=%v maxY=%v", ps.state.Y(), maxYEnd)
	}
}

func TestPanelMotionUserShimmerComposerRingAndSendStopMorphHeadless(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		t.Run(skin, func(t *testing.T) {
			theme.SetSkin(skin)
			e := newEnv(t)
			e.s.themeSig().Set(theme.Pieces())

			pt := ui.NewTester(e.s.PanelView, panelW, panelH)
			settle(pt)

			// Seed an in-flight turn with a pending confirm card + streaming agent bubble.
			ans := make(chan bool, 1)
			cf := &confirmCard{
				req:    mcpserver.ConfirmRequest{Title: "清理过期缓存", Verb: "清理"},
				answer: ans,
				state:  confirmPending,
			}
			e.s.send("帮我清理一下过期缓存", "typed")
			e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "准备为你清理过期缓存…"})
			e.s.addMsg(&message{role: roleCard, confirm: cf, done: true})
			e.s.notifyStreamBusyChange()
			settle(pt)

			joined := strings.Join(pt.Texts(), " | ")
			if !strings.Contains(joined, "停止") || !strings.Contains(joined, "等待你的确认…") {
				t.Fatalf("[%s] expected Stop button & pending confirm status line, got: %s", skin, joined)
			}

			// Click Stop -> instant 0ms confirm unblock, clean morph back to Send, 0 idle frames.
			if err := pt.Click("停止"); err != nil {
				t.Fatalf("[%s] click Stop: %v", skin, err)
			}
			settle(pt)

			select {
			case ok := <-ans:
				if ok {
					t.Fatalf("[%s] expected pending confirm declined on Stop", skin)
				}
			case <-time.After(200 * time.Millisecond):
				t.Fatalf("[%s] Stop must unblock pending confirm gate immediately", skin)
			}

			if e.s.chat.running {
				t.Fatalf("[%s] expected s.chat.running=false after Stop", skin)
			}
			if !strings.Contains(strings.Join(pt.Texts(), " | "), "发送") {
				t.Fatalf("[%s] expected primary button morphed back to Send", skin)
			}
			if pt.Timers() != 0 || pt.FrameRequested() {
				t.Fatalf("[%s] expected clean settle after Stop: timers=%d frameReq=%v", skin, pt.Timers(), pt.FrameRequested())
			}
		})
	}
}

func TestPanelMotionStepGroupCushionedCollapseAndZeroRebuildToggle(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	stepMsg := &message{
		id:   101,
		role: roleStep,
		turn: 1,
		done: true,
		steps: []stepItem{
			{kind: "tool", tool: "todo_list", phase: "search", label: "Searching todos…", doneL: "Searched todos", done: false},
			{kind: "tool", tool: "reminder_list", phase: "search", label: "Checking reminders…", doneL: "Checked reminders", done: false},
		},
	}
	e.s.chat.msgs = []*message{
		{id: 100, role: roleUser, text: "看看今天的安排", done: true, turn: 1},
		stepMsg,
	}
	e.s.chat.next = 101

	tt := ui.NewTester(func() {
		ui.Themed(e.s.themeSig()).Children(func() {
			ui.Column().Children(func() {
				ui.Dynamic(func() {
					_ = e.s.revSig().Get()
					e.s.stepGroupView(stepMsg)
				})
			})
		})
	}, 400, 300)
	settle(tt)

	// 1. Live step group starts expanded so step rows are visible.
	before := strings.Join(tt.Texts(), " | ")
	if !strings.Contains(before, "Searched todos") || !strings.Contains(before, "Checked reminders") {
		t.Fatalf("expected live step group expanded initially, got: %s", before)
	}

	// 2. TurnDone collapses step group synchronously in headless mode (0 timers).
	for i := range stepMsg.steps {
		stepMsg.steps[i].done = true
	}
	e.s.panelOnTurnDone(1)
	e.s.invalidate()
	settle(tt)

	afterDone := strings.Join(tt.Texts(), " | ")
	if strings.Contains(afterDone, "查看执行轨迹") {
		t.Fatalf("expected step group body collapsed after panelOnTurnDone, got: %s", afterDone)
	}
	if tt.Timers() != 0 || tt.FrameRequested() {
		t.Fatalf("expected 0 timers and 0 idle frames after headless panelOnTurnDone: timers=%d frameReq=%v", tt.Timers(), tt.FrameRequested())
	}

	// 3. Clicking header expands & re-collapses with ZERO full-window revSig rebuilds!
	summary, _, _ := stepGroupSummary(stepMsg.steps)
	revBefore := e.s.revSig().Peek()
	if err := tt.Click(summary); err != nil {
		t.Fatalf("click step group expand (%q): %v", summary, err)
	}
	settle(tt)
	if got := e.s.revSig().Peek(); got != revBefore {
		t.Fatalf("step group expand must NOT trigger revSig rebuild: %d -> %d", revBefore, got)
	}
	if !strings.Contains(strings.Join(tt.Texts(), " | "), "查看执行轨迹") {
		t.Fatalf("expected step group expanded on click, got: %s", strings.Join(tt.Texts(), " | "))
	}

	// User-toggled step group stays open even if panelOnTurnDone runs again.
	e.s.panelOnTurnDone(1)
	settle(tt)
	if !strings.Contains(strings.Join(tt.Texts(), " | "), "查看执行轨迹") {
		t.Fatalf("user-expanded step group must stay open across panelOnTurnDone")
	}

	// Re-collapse on second click with ZERO revSig rebuilds.
	if err := tt.Click(summary); err != nil {
		t.Fatalf("click step group collapse (%q): %v", summary, err)
	}
	settle(tt)
	if got := e.s.revSig().Peek(); got != revBefore {
		t.Fatalf("step group collapse must NOT trigger revSig rebuild: %d -> %d", revBefore, got)
	}
	if strings.Contains(strings.Join(tt.Texts(), " | "), "查看执行轨迹") {
		t.Fatalf("expected step group re-collapsed on second click, got: %s", strings.Join(tt.Texts(), " | "))
	}
}

func TestPanelMotionStreamMarkdownOptsCachingAndHeadlessReveal(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		theme.SetSkin(skin)
		e := newEnv(t)
		opts := e.s.panelStreamMarkdownOpts(13.5)
		if opts == nil || opts.Reveal == nil || opts.Reveal.Fade >= 0 {
			t.Fatalf("[%s] expected headless panelStreamMarkdownOpts with Fade < 0, got %+v", skin, opts)
		}
		if opts != e.s.panelStreamMarkdownOpts(13.5) {
			t.Fatalf("[%s] expected panelStreamMarkdownOpts to reuse cached *markdown.Options per skin+size", skin)
		}
	}
}

type panelTestSuggester struct {
	blockCh chan struct{}
}

func (p *panelTestSuggester) SuggestNext(ctx context.Context, _ agent.SuggestContext) (agent.NextSuggestions, error) {
	select {
	case <-p.blockCh:
	case <-ctx.Done():
		return agent.NextSuggestions{}, ctx.Err()
	}
	return agent.NextSuggestions{}, nil
}

func (p *panelTestSuggester) CompleteDraft(_ context.Context, _ string, _ agent.SuggestContext) (string, error) {
	return "", nil
}

func (p *panelTestSuggester) DecideProactive(_ context.Context, _ agent.ProactiveContext) (agent.ProactiveDecision, error) {
	return agent.ProactiveDecision{}, nil
}

func TestPanelMotionPostTurnHoldSuppressesStaleFallbackChipsDoubleJump(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	sug := &panelTestSuggester{blockCh: make(chan struct{})}
	defer close(sug.blockCh)
	e.s.suggester = sug

	pt := ui.NewTester(e.s.PanelView, panelW, panelH)
	settle(pt)

	// Finish a turn while async Layer 1 LLM suggestions are still in flight.
	e.s.send("列出顶层目录结构", "typed")
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "已完成目录梳理。"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(pt)

	// Immediately after TurnDone: stale Layer 0 fallback chips MUST be suppressed
	// while async LLM suggestions are in flight (zero double-jump!).
	if !e.s.panelPendingNextSugs() {
		t.Fatalf("expected panelPendingNextSugs=true right after TurnDone with active suggester")
	}
	if list, _, _, _, open := e.s.panelSugState(); open || len(list) != 0 {
		t.Fatalf("expected stale fallback chips suppressed while async LLM next steps load, got open=%v len=%d", open, len(list))
	}

	// Explicit "/" slash trigger MUST still open immediately even during the hold window.
	e.s.setChatInput("/")
	if _, _, _, explicit, open := e.s.panelSugState(); !explicit || !open {
		t.Fatalf("expected explicit / trigger to open during hold window: explicit=%v open=%v", explicit, open)
	}
	e.s.setChatInput("")

	// Once async LLM next steps arrive, they reveal smoothly in one single mount!
	e.s.sug.nextItems = []agent.NextStep{
		{Prompt: "查看 main.go 启动流程"},
		{Prompt: "补充单元测试"},
	}
	e.s.invalidate()
	settle(pt)

	if e.s.panelPendingNextSugs() {
		t.Fatalf("expected panelPendingNextSugs=false once LLM nextItems arrived")
	}
	if list, _, _, _, open := e.s.panelSugState(); !open || len(list) < 2 {
		t.Fatalf("expected LLM follow-up chips open, got open=%v len=%d", open, len(list))
	}
	joined := strings.Join(pt.Texts(), " | ")
	if !strings.Contains(joined, "查看 main.go 启动流程") || !strings.Contains(joined, "补充单元测试") {
		t.Fatalf("expected LLM follow-up chips rendered in PanelView, got: %s", joined)
	}

	// If no LLM items arrived and the hold window expires, fallback chips release cleanly once.
	e.s.sug.nextItems = nil
	e.s.ps.turnDoneAt = time.Now().Add(-(panelNextSugsHoldWindow + 50*time.Millisecond))
	if e.s.panelPendingNextSugs() {
		t.Fatalf("expected panelPendingNextSugs=false after hold window expires")
	}
	if pt.Timers() != 0 || pt.FrameRequested() {
		t.Fatalf("expected 0 timers and 0 idle frames in headless mode: timers=%d frameReq=%v", pt.Timers(), pt.FrameRequested())
	}
}

func TestPanelMotionMultilineComposerAndHoverTraceLink(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.settings.update(func(x *Settings) { x.DeveloperMode = true })
	e.s.send("帮我检查一下项目结构", "typed")
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "项目分为 app/ 与 docs/ 两部分。"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	multiline := "请帮我运行一次 ls 命令查看 /Users/lu/Documents/data/local/agent-lite 目录，\n并按以下两点回答：\n1. 列出顶层主要目录\n2. 用两句话概括项目结构"
	e.s.setChatInput(multiline)

	pt := ui.NewTester(e.s.PanelView, panelW, panelH)
	settle(pt)

	if !pt.HasText("Open trace for this turn") {
		t.Fatalf("expected hover-revealed trace micro-button accessible in DeveloperMode: %q", pt.Texts())
	}
	if err := pt.Click("Open trace for this turn"); err != nil {
		t.Fatalf("click trace micro-button: %v", err)
	}
	settle(pt)
	if e.s.frags.byID("builtin:trace") == nil {
		t.Fatalf("expected trace card opened after clicking trace micro-button")
	}
	if pt.Timers() != 0 || pt.FrameRequested() {
		t.Fatalf("expected clean headless settle with multiline composer: timers=%d frameReq=%v", pt.Timers(), pt.FrameRequested())
	}
}
