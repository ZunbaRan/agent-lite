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

func TestFloatingChatBotOnlySessionIsolation(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)

	// 1. Start in Board, create a Bot side chat, then enter a Workbench session.
	if err := e.s.SwitchMode(ModeBoard, "test"); err != nil {
		t.Fatalf("SwitchMode(board): %v", err)
	}
	e.s.startSideChat("日常 Bot 旁聊", "")
	botSideID := e.s.sess.activeID
	e.s.SetDraftText(botSideID, "Bot 旁聊草稿")

	wb := e.s.StartWorkbenchSession("重构代码工作台")
	e.s.SetDraftText(wb.ID, "refactor engine.go")

	// 2. Switching from Board Workbench -> Floating Chat (ModePanel / ModeChat)
	// MUST switch back to the most recent Bot session (never load workbench)
	// while keeping the workbench draft intact!
	if err := e.s.SwitchMode(ModePanel, "console"); err != nil {
		t.Fatalf("SwitchMode(panel): %v", err)
	}
	if e.s.ActiveMode() != ModeChat {
		t.Fatalf("expected ActiveMode=chat, got %q", e.s.ActiveMode())
	}
	if e.s.sess.activeID != botSideID {
		t.Fatalf("expected Floating Chat to return to last Bot session %q, got %q", botSideID, e.s.sess.activeID)
	}
	if e.s.isWorkbenchSessionActive() {
		t.Fatalf("Floating Chat must NEVER hold an active workbench session")
	}
	if got := e.s.DraftText(wb.ID); got != "refactor engine.go" {
		t.Fatalf("workbench draft must be preserved across mode switch, got %q", got)
	}
	if got := e.s.chat.input; got != "Bot 旁聊草稿" {
		t.Fatalf("expected Bot side chat draft restored in Floating Chat, got %q", got)
	}

	// 3. Attempting to switchSession(wb.ID) while Floating Chat is active
	// MUST automatically redirect to Board (ModeBoard) and open the workbench there!
	e.s.switchSession(wb.ID)
	if e.s.ActiveMode() != ModeBoard {
		t.Fatalf("clicking/switching to workbench from Floating Chat must open Board, got mode=%q", e.s.ActiveMode())
	}
	if e.s.sess.activeID != wb.ID {
		t.Fatalf("expected workbench %q active inside Board, got %q", wb.ID, e.s.sess.activeID)
	}

	// 4. Delete the previous Bot side chat; now switching from Workbench -> Floating Chat
	// via ZoomDownMode must fall back cleanly to Main Chat.
	e.s.deleteSideChat(botSideID)
	e.s.switchSession(wb.ID)
	if next := e.s.ZoomDownMode("test"); next != ModeChat || e.s.ActiveMode() != ModeChat {
		t.Fatalf("ZoomDownMode from Board = %q (active=%q), want chat", next, e.s.ActiveMode())
	}
	if e.s.sess.activeID != mainSessionID {
		t.Fatalf("expected fallback to mainSessionID when last Bot side chat deleted, got %q", e.s.sess.activeID)
	}

	// 5. Belt-and-suspenders: if PanelView is ever rendered while a workbench
	// record is forcefully assigned, PanelView shows a Board redirect guard
	// instead of loading workbench messages, and clicking "在看板打开" opens Board.
	e.s.sess.activeID = wb.ID
	pt := ui.NewTester(e.s.PanelView, panelW, panelH)
	settle(pt)
	joined := strings.Join(pt.Texts(), " | ")
	if !strings.Contains(joined, "工作台线程仅支持看板模式") || !strings.Contains(joined, "在看板打开") {
		t.Fatalf("expected PanelView workbench redirect guard, got: %s", joined)
	}
	if err := pt.Click("在看板打开"); err != nil {
		t.Fatalf("click 在看板打开 in PanelView guard: %v", err)
	}
	settle(pt)
	if e.s.ActiveMode() != ModeBoard || e.s.sess.activeID != wb.ID {
		t.Fatalf("expected Board opened with workbench %q, got mode=%q sess=%q", wb.ID, e.s.ActiveMode(), e.s.sess.activeID)
	}

	// 6. Reactive recovery: on the SAME mounted PanelView that previously
	// displayed panel-wb-guard, switching back to a Bot session MUST immediately
	// dismiss the guard and render Bot messages (no stale unsubscribed Dynamic!).
	e.s.EnsureChatSafeSession()
	e.s.chat.msgs = []*message{
		{id: 1, role: roleUser, text: "切回 Bot 对话后的消息", done: true, turn: 1},
		{id: 2, role: roleAgent, text: "已恢复正常 Bot IM 对话视图", done: true, turn: 1},
	}
	e.s.chat.next = 2
	e.s.invalidate()
	settle(pt)
	recovered := strings.Join(pt.Texts(), " | ")
	if strings.Contains(recovered, "工作台线程仅支持看板模式") {
		t.Fatalf("expected PanelView to reactively dismiss workbench guard after switching back to Bot session, got: %s", recovered)
	}
	if !strings.Contains(recovered, "已恢复正常 Bot IM 对话视图") {
		t.Fatalf("expected Bot IM reply to render after guard dismissal, got: %s", recovered)
	}
}

func TestWorkspaceCardSeparatesBotAndWorkbenchThreads(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	_ = e.s.SwitchMode(ModeBoard, "test")
	e.s.startSideChat("产品头脑风暴", "")
	sideID := e.s.sess.activeID
	wb := e.s.StartWorkbenchSession("内核压测工作台")

	// Enter Floating Chat (auto-switches away from workbench) and open workspace card.
	if err := e.s.SwitchMode(ModeChat, "test"); err != nil {
		t.Fatalf("SwitchMode(chat): %v", err)
	}
	e.s.switchSession(mainSessionID)
	f := e.s.openFragment("builtin:workspace", nil, "user")
	if f == nil {
		t.Fatalf("expected builtin:workspace fragment opened")
	}

	wt := ui.NewTester(func() {
		ui.Themed(e.s.themeSig()).Children(func() {
			f.workspaceCardView()
		})
	}, 380, 660)
	settle(wt)

	txt := strings.Join(wt.Texts(), " | ")
	for _, want := range []string{"产品头脑风暴", "工作台线程 · 仅在看板打开", "内核压测工作台", "在看板打开 ↗"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("workspace card missing %q in: %s", want, txt)
		}
	}

	// Clicking the Bot side chat switches cleanly inside Floating Chat.
	if err := wt.Click("产品头脑风暴"); err != nil {
		t.Fatalf("click Bot side chat: %v", err)
	}
	settle(wt)
	if e.s.ActiveMode() != ModeChat || e.s.sess.activeID != sideID {
		t.Fatalf("expected Floating Chat switched to Bot side chat %q, got mode=%q sess=%q", sideID, e.s.ActiveMode(), e.s.sess.activeID)
	}

	// Clicking the Workbench thread MUST NOT load into Floating Chat — opens Board!
	if err := wt.Click("在看板打开：内核压测工作台"); err != nil {
		t.Fatalf("click workbench entry in workspace card: %v", err)
	}
	settle(wt)
	if e.s.ActiveMode() != ModeBoard {
		t.Fatalf("clicking workbench in workspace card must open Board, got mode=%q", e.s.ActiveMode())
	}
	if e.s.sess.activeID != wb.ID {
		t.Fatalf("expected workbench %q active in Board, got %q", wb.ID, e.s.sess.activeID)
	}
}

func TestBotIMStickerFlashJellyKeyframesExhaustive0To2000ms(t *testing.T) {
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
				t.Fatalf("%s at elapsed=%v non-increasing keyframe[%d].At=%v <= [%d].At=%v",
					name, elapsed, i, frames[i].At, i-1, frames[i-1].At)
			}
		}
	}

	// Sweep every single millisecond from -10ms to 2000ms plus critical sub-ms boundaries.
	samples := make([]time.Duration, 0, 2100)
	for ms := -10; ms <= 2000; ms++ {
		samples = append(samples, time.Duration(ms)*time.Millisecond)
	}
	for _, boundary := range []time.Duration{
		70 * time.Millisecond,
		85 * time.Millisecond,
		120 * time.Millisecond,
		150 * time.Millisecond,
		230 * time.Millisecond,
		330 * time.Millisecond,
		340 * time.Millisecond,
		420 * time.Millisecond,
		460 * time.Millisecond,
	} {
		samples = append(samples,
			boundary-500*time.Microsecond,
			boundary-1*time.Microsecond,
			boundary+1*time.Microsecond,
			boundary+500*time.Microsecond,
		)
	}

	for _, elapsed := range samples {
		sx, sy, ty, op, ok := buildBotIMStickerPoseFrames(elapsed)
		if elapsed < botIMMotionTotal {
			if !ok {
				t.Fatalf("expected sticker-jelly pose active at elapsed=%v", elapsed)
			}
			assertStrictlyIncreasing("pose.sx", elapsed, sx)
			assertStrictlyIncreasing("pose.sy", elapsed, sy)
			assertStrictlyIncreasing("pose.y", elapsed, ty)
			assertStrictlyIncreasing("pose.op", elapsed, op)
			if sx[len(sx)-1].Value != 1.0 || sy[len(sy)-1].Value != 1.0 || ty[len(ty)-1].Value != 0.0 || op[len(op)-1].Value != 1.0 {
				t.Fatalf("expected exact final rest (1,1,0,1) at elapsed=%v, got (%v,%v,%v,%v)",
					elapsed, sx[len(sx)-1].Value, sy[len(sy)-1].Value, ty[len(ty)-1].Value, op[len(op)-1].Value)
			}
		} else if ok {
			t.Fatalf("expected sticker-jelly pose finished at elapsed=%v >= %v", elapsed, botIMMotionTotal)
		}

		fx, fo, fok := buildBotIMStickerFlashFrames(elapsed)
		if elapsed < botIMFlashEnd {
			if !fok {
				t.Fatalf("expected single flash active at elapsed=%v", elapsed)
			}
			assertStrictlyIncreasing("flash.x", elapsed, fx)
			assertStrictlyIncreasing("flash.op", elapsed, fo)
			if fo[len(fo)-1].Value != 0 {
				t.Fatalf("expected single flash to fade out to opacity 0 at elapsed=%v, got %v", elapsed, fo[len(fo)-1].Value)
			}
		} else if fok {
			t.Fatalf("expected single flash finished at elapsed=%v >= %v", elapsed, botIMFlashEnd)
		}
	}

	// Verify ONE continuous pop-in -> squash -> elastic stretch rebound without any flat-hold double-bounce.
	sx0, sy0, _, _, _ := buildBotIMStickerPoseFrames(0)
	var sawSquash, sawStretch bool
	for i := range sx0 {
		if i > 0 && i < len(sx0)-1 && sx0[i].Value == 1.0 && sx0[i-1].Value == 1.0 {
			t.Fatalf("unexpected flat dead-hold mid-motion between %v and %v (causes double-bounce perception)", sx0[i-1].At, sx0[i].At)
		}
		if sx0[i].At >= botIMJellyStart {
			if sx0[i].Value > 1.02 && sy0[i].Value < 0.97 {
				sawSquash = true
			}
			if sx0[i].Value < 0.99 && sy0[i].Value > 1.015 {
				sawStretch = true
			}
		}
	}
	if !sawSquash || !sawStretch {
		t.Fatalf("expected continuous squash and elastic rebound beats in arrival motion: sawSquash=%v sawStretch=%v", sawSquash, sawStretch)
	}

	// Verify botIMSafeKeyframes never panics inside a real MyGo ui.Tester at boundary offsets.
	tt := ui.NewTester(func() {
		for _, off := range []time.Duration{0, 70 * time.Millisecond, 85 * time.Millisecond, 120 * time.Millisecond, 230 * time.Millisecond, 419 * time.Millisecond, 459 * time.Millisecond} {
			if sx, sy, ty, op, ok := buildBotIMStickerPoseFrames(off); ok {
				_ = botIMSafeKeyframes(sx)
				_ = botIMSafeKeyframes(sy)
				_ = botIMSafeKeyframes(ty)
				_ = botIMSafeKeyframes(op, ui.KeyframeOptions{NonMotion: true})
			}
			if fx, fo, ok := buildBotIMStickerFlashFrames(off); ok {
				_ = botIMSafeKeyframes(fx)
				_ = botIMSafeKeyframes(fo, ui.KeyframeOptions{NonMotion: true})
			}
		}
		// Adversarial collapsed input falls back safely.
		fb := botIMSafeKeyframes([]ui.Keyframe{{At: 0, Value: 1}, {At: 0, Value: 1}})
		if fb.Get() != 1 {
			t.Errorf("expected degenerate fallback=1, got %v", fb.Get())
		}
	}, 200, 120)
	settle(tt)

	// Verify 3-dot breathing indicator math stays bounded and staggered across full [0, 1) cycle.
	for step := 0; step < 100; step++ {
		phase := float32(step) / 100.0
		for dot := range 3 {
			op, dy := botIMTypingDotState(phase, dot)
			if op < 0.30 || op > 1.01 {
				t.Fatalf("dot %d opacity out of bounds at phase=%v: %v", dot, phase, op)
			}
			if dy > 0.01 || dy < -2.5 {
				t.Fatalf("dot %d offsetY out of bounds at phase=%v: %v", dot, phase, dy)
			}
		}
	}
}

func TestBotIMNonStreamingWholeBubbleAndTypingIndicatorPanelAndBoard(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		t.Run(skin, func(t *testing.T) {
			theme.SetSkin(skin)
			e := seedConsoleChatEnv(t)
			e.s.ShowConsole("test")

			pt := ui.NewTester(e.s.PanelView, panelW, panelH)
			ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
			settle(pt)
			settle(ct)

			// 1. Send message -> user bubble armed with sticker-flash-jelly, "正在输入…" visible in BOTH surfaces.
			e.s.send("帮我查一下今天会议重点", "typed")
			settle(pt)
			settle(ct)

			var userMsg *message
			for _, m := range e.s.chat.msgs {
				if m.role == roleUser {
					userMsg = m
				}
			}
			if userMsg == nil || !e.s.isBotIMBubbleStickerArmed(userMsg.id) {
				t.Fatalf("[%s] expected user bubble armed for sticker-flash-jelly", skin)
			}

			for name, txt := range map[string]string{
				"Panel": strings.Join(pt.Texts(), " | "),
				"Board": strings.Join(ct.Texts(), " | "),
			} {
				if !strings.Contains(txt, "正在输入…") {
					t.Fatalf("[%s/%s] expected '正在输入…' typing bubble while running, got: %s", skin, name, txt)
				}
				if strings.Contains(txt, "正在思考…") || strings.Contains(txt, "思考中…") {
					t.Fatalf("[%s/%s] Bot IM must NOT show technical thinking cue, got: %s", skin, name, txt)
				}
			}

			// 2. ThinkDelta + streaming TextDelta MUST NOT render half-baked streaming text in Bot IM!
			e.s.applyEvent(agent.Event{Kind: agent.ThinkDelta, Text: "内部推理步骤不应暴露"})
			e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "我先帮你翻一下今天的日程"})
			pt.Frame()
			ct.Frame()
			settle(pt)
			settle(ct)

			for name, txt := range map[string]string{
				"Panel": strings.Join(pt.Texts(), " | "),
				"Board": strings.Join(ct.Texts(), " | "),
			} {
				if strings.Contains(txt, "内部推理步骤不应暴露") {
					t.Fatalf("[%s/%s] thinking text must stay hidden in Bot IM", skin, name)
				}
				if strings.Contains(txt, "我先帮你翻一下今天的日程") {
					t.Fatalf("[%s/%s] unfinished streaming text must stay hidden in Bot IM, got: %s", skin, name, txt)
				}
				if !strings.Contains(txt, "正在输入…") {
					t.Fatalf("[%s/%s] '正在输入…' must stay visible while streaming in Bot IM, got: %s", skin, name, txt)
				}
			}

			// 3. ToolStart closes the mid-loop segment (done=true) -> pops in as a complete IM bubble
			// with sticker-flash-jelly armed, while "正在输入…" continues below it!
			e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "calendar_list", ToolID: "cal1"})
			settle(pt)
			settle(ct)

			var midMsg *message
			for _, m := range e.s.chat.msgs {
				if m.role == roleAgent && m.done {
					midMsg = m
				}
			}
			if midMsg == nil || !e.s.isBotIMBubbleStickerArmed(midMsg.id) {
				t.Fatalf("[%s] expected completed mid-loop agent bubble armed for sticker-flash-jelly", skin)
			}
			for name, txt := range map[string]string{
				"Panel": strings.Join(pt.Texts(), " | "),
				"Board": strings.Join(ct.Texts(), " | "),
			} {
				if !strings.Contains(txt, "我先帮你翻一下今天的日程") {
					t.Fatalf("[%s/%s] expected completed mid-loop bubble rendered, got: %s", skin, name, txt)
				}
				if !strings.Contains(txt, "正在输入…") {
					t.Fatalf("[%s/%s] expected '正在输入…' to remain while tool runs, got: %s", skin, name, txt)
				}
			}

			// 4. Confirm card, artifact card, and error notice still render normally in Bot IM!
			ans := make(chan bool, 1)
			cf := &confirmCard{
				req:    mcpserver.ConfirmRequest{Title: "发送会议纪要邮件", Verb: "发送"},
				answer: ans,
				state:  confirmPending,
			}
			e.s.addMsg(&message{role: roleCard, confirm: cf, done: true})
			e.s.addMsg(&message{role: roleCard, card: &card.Card{Title: "今日会议摘要卡"}, done: true})
			e.s.notice("网络轻微波动，已自动重试", true)
			settle(pt)
			settle(ct)

			for name, txt := range map[string]string{
				"Panel": strings.Join(pt.Texts(), " | "),
				"Board": strings.Join(ct.Texts(), " | "),
			} {
				for _, want := range []string{"发送会议纪要邮件", "今日会议摘要卡", "网络轻微波动，已自动重试"} {
					if !strings.Contains(txt, want) {
						t.Fatalf("[%s/%s] Bot IM must keep %q visible, got: %s", skin, name, want, txt)
					}
				}
				if strings.Contains(txt, "正在输入…") {
					t.Fatalf("[%s/%s] '正在输入…' should pause while waiting on pending confirm card", skin, name)
				}
			}
			e.s.answerConfirm(cf, true)

			// 5. Post-tool final reply streams internally (hidden) and pops in whole on TurnDone!
			e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "calendar_list", ToolID: "cal1"})
			e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "今天下午 2 点有架构评审周会，请提前准备方案。"})
			settle(pt)
			settle(ct)

			if strings.Contains(strings.Join(pt.Texts(), " | "), "今天下午 2 点有架构评审周会") {
				t.Fatalf("[%s] Panel must not leak unfinished post-tool streaming text", skin)
			}
			if strings.Contains(strings.Join(ct.Texts(), " | "), "今天下午 2 点有架构评审周会") {
				t.Fatalf("[%s] Board IM must not leak unfinished post-tool streaming text", skin)
			}

			e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
			settle(pt)
			settle(ct)

			var finalMsg *message
			for _, m := range e.s.chat.msgs {
				if m.role == roleAgent && strings.Contains(m.text, "架构评审周会") {
					finalMsg = m
				}
			}
			if finalMsg == nil || !e.s.isBotIMBubbleStickerArmed(finalMsg.id) {
				t.Fatalf("[%s] expected final Bot IM reply armed with sticker-flash-jelly motion", skin)
			}
			for name, txt := range map[string]string{
				"Panel": strings.Join(pt.Texts(), " | "),
				"Board": strings.Join(ct.Texts(), " | "),
			} {
				if !strings.Contains(txt, "今天下午 2 点有架构评审周会") {
					t.Fatalf("[%s/%s] expected complete final reply after TurnDone, got: %s", skin, name, txt)
				}
				if strings.Contains(txt, "正在输入…") {
					t.Fatalf("[%s/%s] expected '正在输入…' gone after TurnDone, got: %s", skin, name, txt)
				}
			}
			if pt.Timers() != 0 || pt.FrameRequested() || ct.Timers() != 0 || ct.FrameRequested() {
				t.Fatalf("[%s] expected zero timers/idle frames after TurnDone", skin)
			}
		})
	}
}

func TestBotIMTypingIndicatorEnglishLocaleAndHistoryNoReplay(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.settings.update(func(x *Settings) { x.Language = LangEN })
	e.s.uiChinese = false
	e.s.chat.msgs = []*message{
		{id: 10, role: roleUser, text: "Hello history", done: true, turn: 1},
		{id: 11, role: roleAgent, text: "Historical reply", done: true, turn: 1},
	}
	e.s.chat.next = 11

	pt := ui.NewTester(e.s.PanelView, panelW, panelH)
	settle(pt)

	// Historical messages already present on initial load MUST NOT arm sticker animation.
	if e.s.isBotIMBubbleStickerArmed(10) || e.s.isBotIMBubbleStickerArmed(11) {
		t.Fatalf("historical messages must not replay sticker-flash-jelly animation")
	}

	// English locale shows "Typing…".
	e.s.chat.running = true
	e.s.beginStreamTurn()
	e.s.invalidate()
	settle(pt)
	if !strings.Contains(strings.Join(pt.Texts(), " | "), "Typing…") {
		t.Fatalf("expected English 'Typing…' indicator in PanelView, got: %v", pt.Texts())
	}
	e.s.chat.running = false
	e.s.notifyStreamTurnDone()
	e.s.invalidate()
	settle(pt)
}

func TestBoardWorkbenchStreamingUnaffectedByBotIMNonStreaming(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")
	_ = e.s.StartWorkbenchSession("流式输出验证工作台")

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	e.s.send("帮我分析代码差异", "console")
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "工作台流式内容必须实时可见"})
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "工作台流式内容必须实时可见") {
		t.Fatalf("Board Workbench must keep live streaming text visible before TurnDone, got: %s", joined)
	}
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(ct)
}

func TestBotIMBubbleNeverReplaysAfterStickerCompletesOrTurnDone(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := seedConsoleChatEnv(t)
	e.s.ShowConsole("test")
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	// 1. Send a user message -> armed once, AND immediately marks s.seen for both c:msg & p:msg!
	e.s.send("帮我查一下今天日程", "console")
	settle(ct)

	var userMsg *message
	for _, m := range e.s.chat.msgs {
		if m.role == roleUser {
			userMsg = m
		}
	}
	if userMsg == nil {
		t.Fatalf("expected user message")
	}
	if !e.s.isBotIMBubbleStickerArmed(userMsg.id) {
		t.Fatalf("expected newly sent user bubble to be armed on initial render")
	}
	if !e.s.seen[fmt.Sprintf("c:msg:%d", userMsg.id)] || !e.s.seen[fmt.Sprintf("p:msg:%d", userMsg.id)] {
		t.Fatalf("expected s.seen marked for c:msg and p:msg when sticker arms so s.enter() can NEVER replay after animation completes")
	}

	// Simulate the 460ms arrival finishing on a live window.
	bm := botIMExt(e.s)
	bm.stickerStarted[userMsg.id] = time.Now().Add(-botIMMotionTotal - 20*time.Millisecond)
	bm.stickerDone[userMsg.id] = true
	delete(bm.stickerPending, userMsg.id)
	delete(bm.stickerStarted, userMsg.id)

	// Calling markStreamUserMsg / markLatestUserMsgShimmer / syncBotIMMotionState again MUST NOT re-arm!
	e.s.markStreamUserMsg(userMsg.id)
	e.s.markLatestUserMsgShimmer()
	e.s.markBotIMBubbleSticker(userMsg.id)
	e.s.syncBotIMMotionState()
	if e.s.isBotIMBubbleStickerArmed(userMsg.id) {
		t.Fatalf("user bubble must NEVER re-arm after completing its single arrival animation")
	}

	// 2. Agent finishes a message mid-loop, completes its arrival, then TurnDone fires markStreamTurnJelly(id).
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "下午 3 点有个产品评审会。"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "calendar", ToolID: "c1"})
	settle(ct)
	var agentMsg *message
	for _, m := range e.s.chat.msgs {
		if m.role == roleAgent && m.done {
			agentMsg = m
		}
	}
	if agentMsg == nil {
		t.Fatalf("expected completed mid-loop agent message")
	}
	if !e.s.isBotIMBubbleStickerArmed(agentMsg.id) {
		t.Fatalf("expected newly finished agent bubble to be armed once")
	}
	if !e.s.seen[fmt.Sprintf("c:msg:%d", agentMsg.id)] || !e.s.seen[fmt.Sprintf("p:msg:%d", agentMsg.id)] {
		t.Fatalf("expected s.seen marked for agent bubble when sticker arms")
	}

	// Mark agent bubble's arrival completed, then trigger TurnDone (which calls markStreamTurnJelly).
	bm.stickerDone[agentMsg.id] = true
	delete(bm.stickerPending, agentMsg.id)
	delete(bm.stickerStarted, agentMsg.id)
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "calendar", ToolID: "c1", Text: "ok"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(ct)

	if e.s.isBotIMBubbleStickerArmed(agentMsg.id) {
		t.Fatalf("agent bubble must NEVER re-arm on TurnDone after already playing its arrival animation")
	}
}
