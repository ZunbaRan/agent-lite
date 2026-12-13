package shell

import (
	"strings"
	"testing"

	"agentlite/internal/agent"
	"agentlite/internal/mcpserver"
)

func TestParseDeliveryDirective(t *testing.T) {
	cases := []struct {
		in       string
		wantTier DeliveryTier
		wantText string
	}{
		{"", DeliverySilent, ""},
		{"   ", DeliverySilent, ""},
		{"NO_REPLY", DeliverySilent, ""},
		{"[NO_REPLY]", DeliverySilent, ""},
		{"[SILENT]", DeliverySilent, ""},
		{"[silent] nothing changed", DeliverySilent, ""},
		{"[AMBIENT] 后台周报已整理完毕", DeliveryAmbient, "后台周报已整理完毕"},
		{"[quiet]: 同步完成", DeliveryAmbient, "同步完成"},
		{"[AMBIENT]   ", DeliverySilent, ""},
		{"[NOTIFY] 报告已就绪", DeliveryBubble, "报告已就绪"},
		{"后台报告已生成，点击卡片查看。", DeliveryBubble, "后台报告已生成，点击卡片查看。"},
	}
	for _, tc := range cases {
		tier, text := parseDeliveryDirective(tc.in)
		if tier != tc.wantTier || text != tc.wantText {
			t.Errorf("parseDeliveryDirective(%q) = (%v, %q), want (%v, %q)", tc.in, tier, text, tc.wantTier, tc.wantText)
		}
	}
}

func TestProvisionalNarrationPreservedMidLoop(t *testing.T) {
	e := newEnv(t)
	e.s.send("帮我汇总今天的安排", "test")

	// Step 1 mid-loop message before tool 1
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "我先帮你查一下待办…"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "todo_list", ToolID: "t1"})
	if last := e.s.chat.msgs[len(e.s.chat.msgs)-1]; last.role != roleAgent || !last.provisional {
		t.Fatalf("expected pre-tool message to be tagged provisional, got role=%v provisional=%v", last.role, last.provisional)
	}
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "todo_list", ToolID: "t1"})

	// Step 2 mid-loop message before tool 2 (step 1 stays visible in conversation)
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "再看下提醒…"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "reminder_list", ToolID: "t2"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "reminder_list", ToolID: "t2"})

	// Final user-facing answer
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "今天共有 2 个待办和 1 个提醒，已帮你整理好了。"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	var agentBubbles []*message
	for _, m := range e.s.chat.msgs {
		if m.role == roleAgent {
			agentBubbles = append(agentBubbles, m)
		}
	}
	if len(agentBubbles) != 3 {
		t.Fatalf("expected 2 mid-loop bubbles + 1 final bubble (3 total), got %d", len(agentBubbles))
	}
	if !agentBubbles[0].provisional || !strings.Contains(agentBubbles[0].text, "查一下待办") {
		t.Fatalf("expected first mid-loop bubble preserved, got %+v", agentBubbles[0])
	}
	if !agentBubbles[1].provisional || !strings.Contains(agentBubbles[1].text, "再看下提醒") {
		t.Fatalf("expected second mid-loop bubble preserved, got %+v", agentBubbles[1])
	}
	if agentBubbles[2].provisional || !strings.Contains(agentBubbles[2].text, "今天共有 2 个待办") {
		t.Fatalf("unexpected final bubble: provisional=%v text=%q", agentBubbles[2].provisional, agentBubbles[2].text)
	}
}

func TestProvisionalPromotedWhenTrailingToolOnly(t *testing.T) {
	e := newEnv(t)
	e.s.send("帮我记一个待办", "test")

	// Model writes the real answer first, then calls show_chips at the tail.
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "已帮你记下今天的待办。"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "show_chips", ToolID: "c1"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "show_chips", ToolID: "c1"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	var agentBubbles []*message
	for _, m := range e.s.chat.msgs {
		if m.role == roleAgent {
			agentBubbles = append(agentBubbles, m)
		}
	}
	if len(agentBubbles) != 1 {
		t.Fatalf("expected trailing-tool reply to be promoted, got %d bubbles", len(agentBubbles))
	}
	if agentBubbles[0].provisional || agentBubbles[0].text != "已帮你记下今天的待办。" {
		t.Fatalf("unexpected promoted bubble: provisional=%v text=%q", agentBubbles[0].provisional, agentBubbles[0].text)
	}
}

func TestShowChipsPreservesPrecedingAnswerWhenFollowUpFollows(t *testing.T) {
	e := newEnv(t)
	e.s.send("帮我把待办卡片关掉", "test")

	// Work tool -> real confirmation -> show_chips -> trailing follow-up question.
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "mcp__lite__ui_control", ToolID: "u1"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "mcp__lite__ui_control", ToolID: "u1"})
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "待办卡片已关掉 ✅"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "mcp__lite__show_chips", ToolID: "c1"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "mcp__lite__show_chips", ToolID: "c1"})
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "要不要把剩下的两张卡片也并到左边？"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	var agentBubbles []*message
	for _, m := range e.s.chat.msgs {
		if m.role == roleAgent {
			agentBubbles = append(agentBubbles, m)
		}
	}
	if len(agentBubbles) != 1 {
		t.Fatalf("expected 1 cohesive reply bubble, got %d", len(agentBubbles))
	}
	got := agentBubbles[0].text
	if !strings.Contains(got, "待办卡片已关掉 ✅") || !strings.Contains(got, "要不要把剩下的两张卡片也并到左边？") {
		t.Fatalf("show_chips swallowed preceding answer; got=%q", got)
	}
}

func TestShowChipsDeduplicatesParrotRestatement(t *testing.T) {
	e := newEnv(t)
	e.s.send("帮我记一条待办：明天上午10点给客户发方案", "test")

	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "mcp__lite__todo_add", ToolID: "t1"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "mcp__lite__todo_add", ToolID: "t1"})
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "已经记好了：明天上午 10:00 给客户发方案。需要我再加一个 9:45 的提醒吗？"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "mcp__lite__show_chips", ToolID: "c1"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "mcp__lite__show_chips", ToolID: "c1"})
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "我已经把这条待办记下来了：明天上午 10:00 给客户发方案。要我再加一个 9:45 的提醒吗？"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	var agentBubbles []*message
	for _, m := range e.s.chat.msgs {
		if m.role == roleAgent {
			agentBubbles = append(agentBubbles, m)
		}
	}
	if len(agentBubbles) != 1 {
		t.Fatalf("expected 1 deduplicated bubble, got %d", len(agentBubbles))
	}
	if strings.Count(agentBubbles[0].text, "给客户发方案") != 1 {
		t.Fatalf("expected parrot restatement to be deduplicated, got=%q", agentBubbles[0].text)
	}
}

func TestAutonomousSilentSuppressesBubbleAndPulse(t *testing.T) {
	e := newEnv(t)
	beforePulse := e.s.pulseRun

	e.s.applyEvent(agent.Event{Kind: agent.StatusChg, Status: agent.Busy})
	if !e.s.bgWakeupTurn {
		t.Fatalf("expected autonomous bgWakeupTurn")
	}
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "NO_REPLY"})
	e.s.applyEvent(agent.Event{Kind: agent.StatusChg, Status: agent.Ready})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	for _, m := range e.s.chat.msgs {
		if m.role == roleAgent {
			t.Fatalf("expected NO_REPLY autonomous turn to produce 0 bubbles, got %q", m.text)
		}
	}
	if len(e.s.activeAmbientNotes()) != 0 {
		t.Fatalf("expected 0 ambient notes for NO_REPLY")
	}
	// beginAutonomousTurn pulsed once on wakeup, TurnDone must NOT add a second completion pulse.
	if e.s.pulseRun > beforePulse+1 {
		t.Fatalf("expected no completion pulse for silent autonomous turn")
	}
}

func TestAutonomousAmbientRoutesToQuietNotes(t *testing.T) {
	e := newEnv(t)

	e.s.applyEvent(agent.Event{Kind: agent.StatusChg, Status: agent.Busy})
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "[AMBIENT] 竞品周报已归档到 Tasks"})
	e.s.applyEvent(agent.Event{Kind: agent.StatusChg, Status: agent.Ready})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	for _, m := range e.s.chat.msgs {
		if m.role == roleAgent {
			t.Fatalf("expected [AMBIENT] autonomous turn to suppress chat bubble, got %q", m.text)
		}
	}
	notes := e.s.activeAmbientNotes()
	if len(notes) != 1 || notes[0].Text != "竞品周报已归档到 Tasks" {
		t.Fatalf("unexpected ambient notes: %+v", notes)
	}
	e.s.dismissAmbientNotes()
	if len(e.s.activeAmbientNotes()) != 0 {
		t.Fatalf("expected ambient notes dismissed")
	}
}

func TestUserTurnNeverSwallowsNoReply(t *testing.T) {
	e := newEnv(t)
	e.s.send("静默哨兵关键字是什么？", "test")
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "NO_REPLY"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	found := false
	for _, m := range e.s.chat.msgs {
		if m.role == roleAgent && m.text == "NO_REPLY" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected user-initiated reply 'NO_REPLY' to remain visible")
	}
}

func TestAttentionItemsPriorityOrder(t *testing.T) {
	e := newEnv(t)
	e.s.addMsg(&message{
		role: roleCard,
		confirm: &confirmCard{
			req:   mcpserver.ConfirmRequest{Title: "Delete 3 finished todos"},
			state: confirmPending,
		},
	})
	e.s.recordAmbientNote("后台调研报告已生成")

	items := e.s.attentionItems()
	if len(items) < 2 {
		t.Fatalf("expected at least 2 attention items, got %+v", items)
	}
	if items[0].Group != AttentionDecide {
		t.Fatalf("expected first attention item to be decide, got %+v", items[0])
	}
	if items[1].Group != AttentionReady {
		t.Fatalf("expected second attention item to be ready, got %+v", items[1])
	}
}

func TestOneShotPopInToLiveStream120Hz(t *testing.T) {
	e := newEnv(t)
	e.s.send("帮我总结一下进度", "test")

	// Before first answer token arrives, statusLineText shows Thinking cue.
	if st := e.s.statusLineText(); st == "" {
		t.Fatalf("expected active thinking status line before first token")
	}

	// Pre-tool commentary emitted mid-loop stays visible in Personal Agent &
	// Chat modes while statusLineText displays the active running tool below it.
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "我先查一下最新进度…"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "todo_list", ToolID: "t1"})
	prov := e.s.chat.msgs[len(e.s.chat.msgs)-1]
	if prov.role != roleAgent || !prov.provisional {
		t.Fatalf("expected pre-tool message to be tagged provisional, got %+v", prov)
	}
	if !e.s.messageVisible(prov) || !e.s.consoleMessageVisible(prov) {
		t.Fatalf("substantive mid-loop agent commentary must remain visible while tools run")
	}
	if st := e.s.statusLineText(); st == "" {
		t.Fatalf("expected active tool status line while tool is running")
	}
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "todo_list", ToolID: "t1"})

	// Post-tool first answer token streams live immediately in BOTH Panel & Lite
	// and smoothly collapses statusLineText.
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "第一段进度"})
	last := e.s.lastAgentMsg()
	if last == nil || last.done {
		t.Fatalf("expected in-flight agent message before TurnDone, got %+v", last)
	}
	if !e.s.messageVisible(last) {
		t.Fatalf("live non-provisional agent message must stream immediately before TurnDone")
	}
	if replyTurns, _, _, _, showCards, _ := e.s.liteViewState(); !showCards || len(replyTurns) != 1 {
		t.Fatalf("expected Lite to expose live streaming turn immediately, got showCards=%v turns=%d", showCards, len(replyTurns))
	}
	if st := e.s.statusLineText(); st != "" {
		t.Fatalf("expected statusLineText to collapse once live answer tokens stream, got %q", st)
	}

	// Subsequent TextDelta tokens and silent trailing show_chips MUST update
	// per-message reactive signals with ZERO full-window revSig rebuilds!
	revBefore := e.s.revSig().Peek()
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "，以及第二段结论。"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "show_chips", ToolID: "c1"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "show_chips", ToolID: "c1"})
	if revAfter := e.s.revSig().Peek(); revAfter != revBefore {
		t.Fatalf("streaming TextDelta / silent show_chips must NOT trigger s.invalidate(): rev %d -> %d", revBefore, revAfter)
	}
	sigs := streamExt(e.s).msgSigs[last.id]
	if sigs == nil || sigs.text.Peek() != "第一段进度，以及第二段结论。" || sigs.done.Peek() {
		t.Fatalf("expected reactive stream signal updated with live text and done=false, got sigs=%+v", sigs)
	}

	// TurnDone marks the message done and settles reactive signals cleanly.
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	if !last.done || !e.s.messageVisible(last) || !sigs.done.Peek() {
		t.Fatalf("expected completed agent message and done signal after TurnDone")
	}
	if replyTurns, _, _, _, showCards, _ := e.s.liteViewState(); !showCards || len(replyTurns) != 1 {
		t.Fatalf("expected Lite to keep 1 complete reply card on TurnDone, got showCards=%v turns=%d", showCards, len(replyTurns))
	}
	if st := e.s.statusLineText(); st != "" {
		t.Fatalf("expected empty status line after TurnDone, got %q", st)
	}
}
