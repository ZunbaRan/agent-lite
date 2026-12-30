package shell

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pi-go/pkg/ai"
	"pi-go/pkg/session"

	"agentlite/internal/agent"
)

type recordingMainBackend struct {
	*mockRichBackend
	recordedMu sync.Mutex
	recorded   [][2]string
}

func (b *recordingMainBackend) RecordParallelExchange(userText, assistantText string) error {
	b.recordedMu.Lock()
	b.recorded = append(b.recorded, [2]string{userText, assistantText})
	b.recordedMu.Unlock()
	return nil
}

func TestQueuedFollowUpNeverRendersReplyBeforeQuestion(t *testing.T) {
	e, _, spawned, mu := setupRichShell(t)
	wb := e.s.StartWorkbenchSession("Queue Order WB")
	mu.Lock()
	wbB := spawned[wb.ID]
	mu.Unlock()

	// 1. Send Question 1 and keep turn running.
	e.s.send("这个Skill建议是什么逻辑会出现呢？", "console-workbench")
	waitUntil(t, 2*time.Second, func() bool {
		wbB.mu.Lock()
		defer wbB.mu.Unlock()
		return len(wbB.prompts) == 1
	}, "turn 1 prompt")

	// 2. While Question 1 is still running, queue Question 2 via Enter.
	e.s.send("哎，你现在是处于一个什么样的模式啊？", "console-workbench")
	waitUntil(t, 2*time.Second, func() bool {
		wbB.mu.Lock()
		defer wbB.mu.Unlock()
		return len(wbB.followUps) == 1
	}, "turn 2 follow-up queued")
	if e.s.chat.queuedCount != 1 {
		t.Fatalf("expected queuedCount=1 before dequeue, got %d", e.s.chat.queuedCount)
	}

	// 3. Turn 1 emits its reply, then pi-go dequeues FollowUp (QueuedTurnStart)
	//    and streams Turn 2's reply BEFORE the final settled TurnDone!
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "第一轮回复：满足多步工具成功条件时触发。"})
	e.s.applyEvent(agent.Event{Kind: agent.QueuedTurnStart, Text: "哎，你现在是处于一个什么样的模式啊？"})
	if e.s.chat.queuedCount != 0 {
		t.Fatalf("expected queuedCount decremented to 0 on QueuedTurnStart, got %d", e.s.chat.queuedCount)
	}
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "ui_control", ToolID: "tc-mode"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "ui_control", ToolID: "tc-mode", Result: "board"})
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "当前模式是看板工作台模式。"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	// Extract conversational (user/agent) bubbles in exact display order.
	var order []string
	for _, m := range e.s.chat.msgs {
		if m == nil || (m.role != roleUser && m.role != roleAgent) || strings.TrimSpace(m.text) == "" {
			continue
		}
		prefix := "A:"
		if m.role == roleUser {
			prefix = "U:"
		}
		order = append(order, prefix+m.text)
	}

	want := []string{
		"U:这个Skill建议是什么逻辑会出现呢？",
		"A:第一轮回复：满足多步工具成功条件时触发。",
		"U:哎，你现在是处于一个什么样的模式啊？",
		"A:当前模式是看板工作台模式。",
	}
	if len(order) != len(want) {
		t.Fatalf("unexpected bubble count: got %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("bubble ordering mismatch at [%d]:\ngot:  %v\nwant: %v", i, order, want)
		}
	}
}

func TestMuseParallelReceptionAnswersImmediatelyWithoutQueueingWhileTurn1Runs(t *testing.T) {
	e := newEnv(t)
	tmpDir := t.TempDir()

	// Create a real persisted v3 session JSONL file for Main Chat on disk.
	sm, err := session.Create(tmpDir, tmpDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = sm.AppendMessage(ai.NewUserTextMessage("刚才的上下文"))
	_, _ = sm.AppendMessage(ai.Message{
		Role:            ai.RoleAssistant,
		Content:         []ai.ContentBlock{ai.TextBlock("已收到上下文。")},
		ContentIsBlocks: true,
		StopReason:      ai.StopComplete,
		Timestamp:       ai.NowMillis(),
	})
	mainSessFile := sm.SessionFile()
	if _, err := os.Stat(mainSessFile); err != nil {
		t.Fatalf("expected persisted main session file: %v", err)
	}

	mainB := &recordingMainBackend{
		mockRichBackend: newMockRichBackend(mainSessionID, filepath.Dir(mainSessFile)),
	}
	mainB.sessionFile = mainSessFile
	e.s.backend = mainB
	if rec := e.s.mainSession(); rec != nil {
		rec.SessionFile = mainSessFile
	}

	var rxMu sync.Mutex
	var spawnedRxIDs []string
	e.s.backendFactory = func(sessID, sDir, _ string) (agent.Backend, error) {
		rxB := newMockRichBackend(sessID, sDir)
		rxMu.Lock()
		spawnedRxIDs = append(spawnedRxIDs, sessID)
		rxMu.Unlock()
		// Auto-respond immediately whenever the parallel Muse receptionist receives its prompt!
		go func() {
			deadline := time.Now().Add(2 * time.Second)
			for {
				rxB.mu.Lock()
				n := len(rxB.prompts)
				rxB.mu.Unlock()
				if n > 0 {
					rxB.ev <- agent.Event{Kind: agent.TextDelta, Text: "当前处于 Muse 主聊模式，前台随时可接新任务。"}
					rxB.ev <- agent.Event{Kind: agent.TurnDone}
					return
				}
				if time.Now().After(deadline) {
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		return rxB, nil
	}

	// 1. Start Turn 1 on Main Chat (stays running while investigating).
	e.s.send("这个Skill建议是什么逻辑会出现呢？", "console")
	waitUntil(t, 2*time.Second, func() bool {
		mainB.mu.Lock()
		defer mainB.mu.Unlock()
		return len(mainB.prompts) == 1
	}, "main turn 1 started")

	// 2. While Turn 1 is STILL running, send Message 2 in Muse mode!
	e.s.send("哎，你现在是处于一个什么样的模式啊？", "console")

	// Must NOT enter FollowUp queue!
	if e.s.chat.queuedCount != 0 {
		t.Fatalf("expected Muse mode NOT to enter serial FollowUp queue, got queuedCount=%d", e.s.chat.queuedCount)
	}
	mainB.mu.Lock()
	fuLen := len(mainB.followUps)
	mainB.mu.Unlock()
	if fuLen != 0 {
		t.Fatalf("expected 0 FollowUps sent to busy mainB, got %d", fuLen)
	}

	// Wait for the concurrent Muse receptionist reply to arrive BEFORE Turn 1 even finishes!
	waitUntil(t, 3*time.Second, func() bool {
		e.s.runQueued()
		for _, m := range e.s.chat.msgs {
			if m != nil && m.role == roleAgent && m.done && strings.Contains(m.text, "当前处于 Muse 主聊模式") {
				return true
			}
		}
		return false
	}, "parallel Muse receptionist answer while Turn 1 is still running")

	// 3. Now finish Turn 1 later and verify U1->A1 sits cleanly above U2->A2!
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "Skill 建议弹窗在工具调用成功且满足提炼阈值时出现。"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	var order []string
	for _, m := range e.s.chat.msgs {
		if m == nil || (m.role != roleUser && m.role != roleAgent) || strings.TrimSpace(m.text) == "" {
			continue
		}
		p := "A:"
		if m.role == roleUser {
			p = "U:"
		}
		order = append(order, p+m.text)
	}
	want := []string{
		"U:这个Skill建议是什么逻辑会出现呢？",
		"A:Skill 建议弹窗在工具调用成功且满足提炼阈值时出现。",
		"U:哎，你现在是处于一个什么样的模式啊？",
		"A:当前处于 Muse 主聊模式，前台随时可接新任务。",
	}
	if len(order) != len(want) {
		t.Fatalf("unexpected bubble count: got %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("bubble ordering mismatch at [%d]:\ngot:  %v\nwant: %v", i, order, want)
		}
	}

	// Verify completed parallel Q&A was synced back to parent session recorder!
	waitUntil(t, 2*time.Second, func() bool {
		mainB.recordedMu.Lock()
		defer mainB.recordedMu.Unlock()
		return len(mainB.recorded) == 1
	}, "parallel exchange persisted to parent session")
}
