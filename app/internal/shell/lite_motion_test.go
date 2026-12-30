package shell

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"agentlite/internal/agent"
	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

func TestLiteMotionZeroRebuildLiveStreamingAndPhasePillHandoff(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.setLanguage(LangZH)
	lt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 640)
	settle(lt)

	// 1. Send from Lite: outgoing shimmer armed, reactive phase pill shows
	// Thinking cue, primary action morphs in-place to Stop, 0 busy goroutine headless.
	e.s.send("帮我总结今日推进重点", "lite")
	settle(lt)

	var userMsg *message
	for _, m := range e.s.chat.msgs {
		if m.role == roleUser {
			userMsg = m
		}
	}
	if userMsg == nil {
		t.Fatalf("expected user message after send")
	}
	if !streamExt(e.s).shimmerPending[userMsg.id] {
		t.Fatalf("expected outgoing user bubble shimmer armed for msg %d", userMsg.id)
	}
	if streamExt(e.s).busyOn {
		t.Fatalf("headless LiteView must NOT spawn busy ticker goroutine")
	}

	joined := strings.Join(lt.Texts(), " | ")
	if !strings.Contains(joined, "帮我总结今日推进重点") {
		t.Fatalf("expected user prompt pill mounted immediately on submit (zero send black-hole), got: %s", joined)
	}
	if !strings.Contains(joined, "思考中…") {
		t.Fatalf("expected reactive Thinking phase pill before first token, got: %s", joined)
	}
	if !strings.Contains(joined, "停止") {
		t.Fatalf("expected Lite bar primary action morphed to Stop, got: %s", joined)
	}

	// Reactive busySig ticks (e.g. elapsed timer) MUST cause 0 full-window revSig rebuilds.
	revBusy := e.s.revSig().Peek()
	e.s.streamBusySig().Set(e.s.streamBusySig().Peek() + 1)
	lt.Frame()
	if got := e.s.revSig().Peek(); got != revBusy {
		t.Fatalf("busySig tick triggered full-window rebuild: rev %d -> %d", revBusy, got)
	}

	// 2. First TextDelta mounts Lite reply card with live markdown.Stream and
	// user prompt pill, and hands off the live phase pill cleanly.
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "今日推进重点如下：\n\n"})
	lt.Frame()
	settle(lt)

	afterFirst := strings.Join(lt.Texts(), " | ")
	if !strings.Contains(afterFirst, "今日推进重点如下") {
		t.Fatalf("expected live streaming reply card on first TextDelta, got: %s", afterFirst)
	}
	if !strings.Contains(afterFirst, "帮我总结今日推进重点") {
		t.Fatalf("expected user prompt pill in Lite reply card, got: %s", afterFirst)
	}
	if strings.Contains(afterFirst, "思考中…") {
		t.Fatalf("expected live phase pill folded away after handoff to streaming reply, got: %s", afterFirst)
	}

	// 3. Subsequent TextDeltas + silent trailing show_chips MUST stream via
	// per-message Signal with ZERO full-window revSig rebuilds!
	revBefore := e.s.revSig().Peek()
	chunks := []string{
		"1. 完成 **Lite 120Hz 原生流式回复**；\n",
		"2. 接入 `liteScrollState` 重建免疫与弹簧跟随；\n",
		"3. 胶囊输入栏支持双层环绕流光与丝滑收缩。",
	}
	for _, ch := range chunks {
		e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: ch})
		lt.Frame()
	}
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "show_chips", ToolID: "lc1"})
	lt.Frame()
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "show_chips", ToolID: "lc1"})
	lt.Frame()

	if revAfter := e.s.revSig().Peek(); revAfter != revBefore {
		t.Fatalf("Lite streaming TextDelta / silent show_chips triggered full rebuild: rev %d -> %d", revBefore, revAfter)
	}
	midTxt := strings.Join(lt.Texts(), " ")
	for _, want := range []string{"Lite 120Hz 原生流式回复", "liteScrollState", "双层环绕流光与丝滑收缩"} {
		if !strings.Contains(midTxt, want) {
			t.Fatalf("expected streamed chunk %q reactively in LiteView, got: %s", want, midTxt)
		}
	}
	if strings.Contains(midTxt, "思考中…") {
		t.Fatalf("silent show_chips must not flicker phase pill back on: %s", midTxt)
	}

	// 4. TurnDone settles cleanly: primary button morphs Stop -> Send, no orphaned
	// 4-dot trace mark below idle Lite card, 0 timers, 0 idle frames.
	e.s.settings.update(func(x *Settings) { x.DeveloperMode = true })
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(lt)

	finalTxt := strings.Join(lt.Texts(), " | ")
	if !strings.Contains(finalTxt, "发送") {
		t.Fatalf("expected primary action morphed back to Send after TurnDone, got: %s", finalTxt)
	}
	if strings.Contains(finalTxt, "Open trace for this turn") {
		t.Fatalf("expected no orphaned 4-dot trace mark below completed Lite card, got: %s", finalTxt)
	}
	if lt.Timers() != 0 || lt.FrameRequested() {
		t.Fatalf("expected clean headless settle after TurnDone: timers=%d frameReq=%v", lt.Timers(), lt.FrameRequested())
	}
}

func TestLiteMotionBubbleShimmerAndGlowRingReactiveToggleHeadless(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		t.Run(skin, func(t *testing.T) {
			theme.SetSkin(skin)
			e := newEnv(t)
			e.s.setLanguage(LangZH)
			e.s.themeSig().Set(theme.Pieces())

			// Headless markdown stream opts must use synchronous AtOnce with Fade=-1.
			opts := e.s.liteStreamMarkdownOpts()
			if opts == nil || opts.Reveal == nil || opts.Reveal.Unit != markdown.AtOnce || opts.Reveal.Fade != -1 {
				t.Fatalf("expected headless liteStreamMarkdownOpts AtOnce/Fade=-1, got: %+v", opts)
			}

			lt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 640)
			settle(lt)

			// Reactive running toggle via notifyStreamRunStateChange MUST NOT trigger revSig rebuild!
			revBefore := e.s.revSig().Peek()
			e.s.chat.running = true
			e.s.notifyStreamRunStateChange()
			lt.Frame()
			settle(lt)

			if got := e.s.revSig().Peek(); got != revBefore {
				t.Fatalf("glow ring / Send->Stop reactive toggle triggered full rebuild (%s): rev %d -> %d", skin, revBefore, got)
			}
			if !strings.Contains(strings.Join(lt.Texts(), " | "), "停止") {
				t.Fatalf("expected primary button morphed to Stop via reactive runningSig (%s): %q", skin, lt.Texts())
			}
			if lt.Timers() != 0 || lt.FrameRequested() {
				t.Fatalf("headless glow ring while running must emit 0 ui.Loop frames (%s): timers=%d frameReq=%v", skin, lt.Timers(), lt.FrameRequested())
			}

			// Add user prompt + streaming answer + pending confirm, then click Stop:
			// shimmer remains headless-safe (0 frames, never starts timer), confirm unblocks immediately.
			ans := make(chan bool, 1)
			cf := &confirmCard{
				req:    mcpserver.ConfirmRequest{Title: "执行本地检查", Verb: "运行"},
				answer: ans,
				state:  confirmPending,
			}
			uMsg := e.s.addMsg(&message{role: roleUser, text: "帮我检查构建状态", done: true, turn: 1})
			e.s.markStreamUserMsg(uMsg.id)
			e.s.addMsg(&message{role: roleAgent, text: "正在检查构建状态…", done: false, turn: 1})
			e.s.addMsg(&message{role: roleCard, confirm: cf, done: true, turn: 1})
			e.s.invalidate()
			settle(lt)

			if _, started := streamExt(e.s).shimmerStarted[uMsg.id]; started {
				t.Fatalf("headless user bubble shimmer must NOT start live keyframe timer (%s)", skin)
			}

			if err := lt.Click("停止"); err != nil {
				t.Fatalf("click Stop (%s): %v", skin, err)
			}
			settle(lt)

			select {
			case ok := <-ans:
				if ok {
					t.Fatalf("expected pending confirm declined on Stop (%s)", skin)
				}
			case <-time.After(200 * time.Millisecond):
				t.Fatalf("Lite Stop must unblock pending confirm immediately (%s)", skin)
			}
			if e.s.chat.running {
				t.Fatalf("expected s.chat.running=false after Stop (%s)", skin)
			}
			if !strings.Contains(strings.Join(lt.Texts(), " | "), "发送") {
				t.Fatalf("expected primary button morphed back to Send after Stop (%s): %q", skin, lt.Texts())
			}
			if lt.Timers() != 0 || lt.FrameRequested() {
				t.Fatalf("expected 0 timers / 0 idle frames after Stop (%s): timers=%d frameReq=%v", skin, lt.Timers(), lt.FrameRequested())
			}
		})
	}
}

func TestLiteMotionScrollRebuildImmunitySpringFollowAndYield(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.setLanguage(LangZH)

	var sb strings.Builder
	sb.WriteString("长回复流式滚动测试：\n\n")
	for i := 1; i <= 26; i++ {
		fmt.Fprintf(&sb, "%d. 这是第 %d 行详细分析内容，用于撑开 Lite 浮窗卡片 420px 的最大滚动高度并验证重建免疫与弹簧跟随。\n", i, i)
	}
	e.s.addMsg(&message{role: roleUser, text: "给我一份详细排查清单", done: true, turn: 1})
	aMsg := e.s.addMsg(&message{role: roleAgent, text: sb.String(), done: false, turn: 1})
	e.s.chat.running = true
	e.s.beginStreamTurn()
	e.s.notifyStreamTextDelta(aMsg)

	lt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 720)
	settle(lt)

	sv := e.s.liteScrollState()
	maxY0 := sv.MaxY()
	if maxY0 < 80 {
		t.Fatalf("expected overflowing Lite reply ScrollView (MaxY >= 80), got MaxY=%v", maxY0)
	}
	if y0 := sv.Y(); maxY0-y0 > 20 {
		t.Fatalf("expected initial sticky scroll near bottom: y=%v maxY=%v", y0, maxY0)
	}

	// Unrelated full-window rebuilds MUST NOT flash scroll back to y=0!
	e.s.invalidate()
	settle(lt)
	if y1 := sv.Y(); y1 < maxY0-24 {
		t.Fatalf("Lite scroll must preserve bottom position across rebuilds (no y=0 flash): y=%v maxY=%v", y1, sv.MaxY())
	}

	// Simulate user scrolling upward to read earlier lines -> stickToBottom must yield!
	sv.ScrollTo(0, 20)
	lt.Frame()
	lt.Frame()
	if e.s.lite.stickToBottom {
		t.Fatalf("expected stickToBottom=false after user scrolls upward (y=%v maxY=%v)", sv.Y(), sv.MaxY())
	}

	// Streaming additional lines must NOT yank user back to bottom.
	for i := 27; i <= 32; i++ {
		e.s.applyEvent(agent.Event{
			Kind: agent.TextDelta,
			Text: fmt.Sprintf("%d. 追加流式输出行 %d：用户正在向上阅读，不可强行拉回底部。\n", i, i),
		})
		lt.Frame()
	}
	settle(lt)
	if yHeld := sv.Y(); yHeld > 80 {
		t.Fatalf("expected Lite scroll to yield while user reads upward, got y=%v (maxY=%v)", yHeld, sv.MaxY())
	}

	// Full rebuild while scrolled up MUST preserve savedScrollY without snapping to 0 or bottom!
	savedMid := sv.Y()
	e.s.invalidate()
	settle(lt)
	if gotY := sv.Y(); gotY < savedMid-20 || gotY > savedMid+20 {
		t.Fatalf("expected rebuild immunity while scrolled up (want ~%v), got y=%v", savedMid, gotY)
	}

	// Finish turn and start a fresh turn -> re-arms stickToBottom and scrolls to bottom of new card.
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(lt)

	var sb2 strings.Builder
	sb2.WriteString("第二轮长回复：\n\n")
	for i := 1; i <= 26; i++ {
		fmt.Fprintf(&sb2, "%d. 新一轮长输出条目 %d，验证新卡片自动重新贴底。\n", i, i)
	}
	e.s.addMsg(&message{role: roleUser, text: "开始第二轮", done: true, turn: 2})
	e.s.addMsg(&message{role: roleAgent, text: sb2.String(), done: true, turn: 2})
	e.s.invalidate()
	settle(lt)

	if !e.s.lite.stickToBottom {
		t.Fatalf("expected stickToBottom re-armed on new reply turn")
	}
	if maxY2 := sv.MaxY(); maxY2-sv.Y() > 24 {
		t.Fatalf("expected new reply card scrolled near bottom: y=%v maxY=%v", sv.Y(), maxY2)
	}
}

func TestLiteMotionCushionedCollapseSettle(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.setLanguage(LangZH)

	// Start with an active turn + floating reply card so capsule bar can collapse independently.
	e.s.addMsg(&message{role: roleUser, text: "查看今日状态", done: true, turn: 1})
	e.s.addMsg(&message{role: roleAgent, text: "今日所有检查均正常。", done: true, turn: 1})
	e.s.invalidate()

	lt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 640)
	settle(lt)

	if !lt.HasText("今日所有检查均正常。") || !strings.Contains(strings.Join(lt.Texts(), " | "), "发送") {
		t.Fatalf("expected both reply card and Lite capsule mounted: %q", lt.Texts())
	}

	// 1. Collapse Lite capsule bar (outside click while reply stays floating):
	// cushioned Spring{460ms, Bounce: 0.18} collapse must settle cleanly with 0 timers/frames.
	e.s.lite.barHidden = true
	e.s.invalidate()
	settle(lt)

	collapsedTexts := strings.Join(lt.Texts(), " | ")
	if !strings.Contains(collapsedTexts, "今日所有检查均正常。") {
		t.Fatalf("reply card must stay floating after capsule bar collapses: %s", collapsedTexts)
	}
	if strings.Contains(collapsedTexts, "发送") {
		t.Fatalf("expected Lite capsule bar unmounted after cushioned collapse settle: %s", collapsedTexts)
	}
	if lt.Timers() != 0 || lt.FrameRequested() {
		t.Fatalf("expected 0 timers / 0 idle frames after capsule collapse settle: timers=%d frameReq=%v", lt.Timers(), lt.FrameRequested())
	}

	// 2. Re-expand Lite capsule bar -> cushioned spring expand settles cleanly
	// (expandLiteBar focuses the TextInput, which only holds its 1 caret-blink timer).
	e.s.expandLiteBar()
	settle(lt)

	expandedTexts := strings.Join(lt.Texts(), " | ")
	if !strings.Contains(expandedTexts, "发送") || !strings.Contains(expandedTexts, "今日所有检查均正常。") {
		t.Fatalf("expected capsule bar restored beneath floating reply: %s", expandedTexts)
	}
	if lt.Timers() > 1 || lt.FrameRequested() {
		t.Fatalf("expected at most TextInput caret timer & 0 idle frames after capsule expand settle: timers=%d frameReq=%v", lt.Timers(), lt.FrameRequested())
	}

	// 3. Reactive live execution phase pill open -> fold on TurnDone -> cushioned spring settle.
	e.s.chat.running = true
	e.s.beginStreamTurn()
	e.s.notifyStreamRunStateChange()
	settle(lt)
	if !lt.HasText("思考中…") {
		t.Fatalf("expected phase pill mounted while thinking: %q", lt.Texts())
	}

	e.s.chat.running = false
	e.s.notifyStreamTurnDone()
	settle(lt)
	if lt.HasText("思考中…") {
		t.Fatalf("expected phase pill folded away after cushioned spring settle: %q", lt.Texts())
	}
	if lt.Timers() > 1 || lt.FrameRequested() {
		t.Fatalf("expected at most TextInput caret timer & 0 idle frames after phase pill collapse settle: timers=%d frameReq=%v", lt.Timers(), lt.FrameRequested())
	}
}

func TestLiteHideKeepsHiddenSurfaceEmptyNoGhostRemount(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangZH)

	lt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 640)
	settle(lt)
	if len(lt.Texts()) == 0 {
		t.Fatal("expected open LiteView to render capsule and suggestions")
	}

	// Simulate hideLite post-exit completion: closing=false, hidden=true.
	// Subsequent invalidations while hidden MUST NOT remount the composer or
	// suggestion chips into the hidden window's backing store.
	e.s.lite.closing = true
	e.s.invalidate()
	settle(lt)

	e.s.lite.hidden = true
	e.s.lite.closing = false
	e.s.invalidate()
	settle(lt)
	if got := lt.Texts(); len(got) != 0 {
		t.Fatalf("expected 0 mounted texts while Lite window is hidden (preventing post-close ghost flash), got: %v", got)
	}

	// Re-opening clears hidden=false and restores the Lite capsule cleanly.
	e.s.lite.hidden = false
	e.s.invalidate()
	settle(lt)
	if !strings.Contains(strings.Join(lt.Texts(), " | "), "发送") {
		t.Fatalf("expected Lite capsule restored on reopen, got: %v", lt.Texts())
	}
}
