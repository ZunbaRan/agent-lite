package shell

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentlite/internal/agent"
)

type mockInterruptedBackend struct {
	*mockRichBackend
	interrupted   agent.InterruptedTurn
	continueCount atomic.Int32
}

func (b *mockInterruptedBackend) ConsumeInterruptedTurn() (agent.InterruptedTurn, bool) {
	info := b.interrupted
	b.interrupted = agent.InterruptedTurn{}
	if !info.Interrupted() {
		return agent.InterruptedTurn{}, false
	}
	return info, true
}

func (b *mockInterruptedBackend) ContinueInterruptedTurn() error {
	b.continueCount.Add(1)
	return nil
}

func TestDesktopInterruptedTurnRecoveryBarContinueAndDismiss(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	sessPath := filepath.Join(t.TempDir(), "crashed-wb.jsonl")
	_ = os.WriteFile(sessPath, []byte(`{"type":"session","version":3,"id":"wbc","timestamp":"2026-12-30T00:00:00Z","cwd":"/tmp"}`+"\n"), 0o600)

	mb := &mockInterruptedBackend{
		mockRichBackend: newMockRichBackend("wb-crashed-1", filepath.Dir(sessPath)),
		interrupted:     agent.InterruptedTurn{RepairedToolCalls: []string{"edit"}},
	}

	e.s.backendFactory = func(sessID, _, _ string) (agent.Backend, error) {
		return mb, nil
	}

	// Register a second Workbench session backed by crashed-wb.jsonl and switch to it.
	crashedID := "wb-crashed-1"
	e.s.sess.records = append(e.s.sess.records, SessionRecord{
		ID:          crashedID,
		Kind:        "workbench",
		Title:       "Crashed Workbench",
		SessionFile: sessPath,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	})
	e.s.switchSession(crashedID)

	deadline := time.Now().Add(3 * time.Second)
	for {
		settle(ct)
		if _, ok := e.s.activeInterruptedTurn(); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for interrupted turn banner state")
		}
		time.Sleep(10 * time.Millisecond)
	}
	settle(ct)

	// 1. Desktop MUST NOT silently auto-resume without user click!
	if mb.continueCount.Load() != 0 {
		t.Fatalf("desktop must not auto-continue silently, got continueCount=%d", mb.continueCount.Load())
	}
	texts := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(texts, "上次执行意外中断") || !strings.Contains(texts, "继续执行") || !strings.Contains(texts, "忽略") {
		t.Fatalf("expected interrupted recovery bar above composer, got texts: %s", texts)
	}

	// 2. Clicking "继续执行" invokes ContinueInterruptedTurn() and clears the banner.
	if err := ct.Click("继续执行"); err != nil {
		t.Fatalf("click 继续执行: %v", err)
	}
	waitDeadline := time.Now().Add(3 * time.Second)
	for mb.continueCount.Load() == 0 {
		if time.Now().After(waitDeadline) {
			t.Fatal("timed out waiting for ContinueInterruptedTurn call")
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(ct)
	if _, ok := e.s.activeInterruptedTurn(); ok {
		t.Fatal("expected interrupted state cleared after clicking 继续执行")
	}

	// 3. Re-seed interrupted state and verify clicking "忽略" dismisses with 0 extra backend calls.
	e.s.setSessionInterrupted(crashedID, agent.InterruptedTurn{UnansweredUser: true, LastUserText: "hello"})
	e.s.invalidate()
	settle(ct)
	if err := ct.Click("忽略"); err != nil {
		t.Fatalf("click 忽略: %v", err)
	}
	settle(ct)
	if _, ok := e.s.activeInterruptedTurn(); ok {
		t.Fatal("expected interrupted state cleared after clicking 忽略")
	}
	if mb.continueCount.Load() != 1 {
		t.Fatalf("expected clicking 忽略 not to invoke ContinueInterruptedTurn, got %d", mb.continueCount.Load())
	}
}

func TestWorkbenchCodemodeStepRendersModifiedFilePills(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)

	e.s.chat.running = true
	e.s.addMsg(&message{id: e.s.nextMsgID(), role: roleUser, text: "批量重构路由与入口", done: true})
	e.s.applyEvent(agent.Event{
		Kind:   agent.ToolStart,
		Tool:   "codemode",
		ToolID: "cm-pill-1",
		Args:   `{"code":"await tools.write({path:'pkg/api/router.go', content:'...'}); await tools.edit({path:'cmd/server/main.go'})"}`,
	})
	e.s.applyEvent(agent.Event{
		Kind:   agent.ToolEnd,
		Tool:   "codemode",
		ToolID: "cm-pill-1",
		Result: "Script completed",
		Details: map[string]any{
			"calls": []map[string]any{
				{"id": "cm-pill-1/1", "name": "write", "status": "ok", "subject": map[string]any{"path": "pkg/api/router.go"}},
				{"id": "cm-pill-1/2", "name": "edit", "status": "ok", "subject": map[string]any{"path": "cmd/server/main.go"}},
			},
		},
	})
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "已完成重构。"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	settle(ct)

	// Open the worklog if collapsed so step rows mount and verify both file pills appear!
	for _, txt := range ct.Texts() {
		if strings.Contains(txt, "步") || strings.Contains(txt, "step") {
			_ = ct.Click(txt)
			settle(ct)
			break
		}
	}

	allTexts := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(allTexts, "router.go") || !strings.Contains(allTexts, "main.go") {
		t.Fatalf("expected Workbench codemode step row to render router.go and main.go pills, got: %s", allTexts)
	}
}
