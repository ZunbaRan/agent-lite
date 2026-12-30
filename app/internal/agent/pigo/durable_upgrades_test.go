package pigo_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pi-go/pkg/ai"
	"pi-go/pkg/session"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
)

func waitTurnDone(t *testing.T, ch <-chan agent.Event) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Kind == agent.TurnDone {
				return
			}
		case <-timeout:
			t.Fatal("timed out waiting for TurnDone")
		}
	}
}

func TestBackgroundPreCompactionZeroStallSwapAndArchive(t *testing.T) {
	work := t.TempDir()
	agentDir := filepath.Join(work, "agent")
	sessDir := filepath.Join(work, "sessions")

	var summaryCalls atomic.Int32
	var turnCalls atomic.Int32

	streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(8)
		sysPrompt := ai.GetCurrentSystemPrompt(tx.Messages)
		isSummary := strings.Contains(sysPrompt, "context summarization assistant")
		go func() {
			var txt string
			if isSummary {
				summaryCalls.Add(1)
				txt = "## Goal\nPre-compacted session summary.\n\n## Progress\n### Done\n- [x] History summarized in background"
			} else {
				n := turnCalls.Add(1)
				// ~20k chars per turn (~5k tokens) -> 6 turns > 30k tokens (> KeepRecentTokens=20k)
				txt = "Assistant turn reply " + strings.Repeat("detailed-module-context-pkg/api/service.go ", 460) + string(rune('0'+n))
			}
			msg := ai.Message{
				Role:            ai.RoleAssistant,
				Content:         []ai.ContentBlock{ai.TextBlock(txt)},
				ContentIsBlocks: true,
				Provider:        model.Provider,
				Model:           model.ID,
				StopReason:      ai.StopComplete,
				Timestamp:       ai.NowMillis(),
			}
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
			s.End(&msg)
		}()
		return s
	}

	b := pigo.New(pigo.Config{
		AgentDir:   agentDir,
		Cwd:        work,
		SessionDir: sessDir,
		Provider:   "deepseek",
		Model:      "deepseek-v4-flash",
		Env:        map[string]string{"DEEPSEEK_API_KEY": "sk-test"},
		StreamFn:   streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	for i := 0; i < 6; i++ {
		if err := b.Prompt("User turn inspecting app/internal/server/router.go " + strings.Repeat("payload ", 300)); err != nil {
			t.Fatalf("Prompt %d: %v", i, err)
		}
		waitTurnDone(t, b.Events())
	}

	if !b.StartPreCompact("") {
		t.Fatal("expected StartPreCompact to launch background summarization")
	}
	deadline := time.Now().Add(5 * time.Second)
	for !b.HasPreparedCompaction() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for HasPreparedCompaction")
		}
		time.Sleep(10 * time.Millisecond)
	}
	callsAfterPre := summaryCalls.Load()
	if callsAfterPre < 1 {
		t.Fatalf("expected >=1 background summary LLM call, got %d", callsAfterPre)
	}

	// Compact("") must swap the prepared summary atomically with ZERO additional LLM calls!
	swapStart := time.Now()
	if err := b.Compact(""); err != nil {
		t.Fatalf("Compact swap failed: %v", err)
	}
	swapElapsed := time.Since(swapStart)
	if summaryCalls.Load() != callsAfterPre {
		t.Fatalf("expected Compact swap to make 0 extra LLM calls (before=%d after=%d)", callsAfterPre, summaryCalls.Load())
	}
	if swapElapsed > 500*time.Millisecond {
		t.Fatalf("expected instant pre-compaction swap, took %v", swapElapsed)
	}

	econ := b.TokenEconStats()
	if econ.LastArchivePath == "" || !econ.LastGapVerified {
		t.Fatalf("expected lossless archive + gap verification on pre-compaction swap, got %+v", econ)
	}
	if _, err := os.Stat(econ.LastArchivePath); err != nil {
		t.Fatalf("expected lossless archive markdown on disk at %s: %v", econ.LastArchivePath, err)
	}
}

func TestInterruptedToolTailAutoRepairAndContinue(t *testing.T) {
	work := t.TempDir()
	agentDir := filepath.Join(work, "agent")
	sessDir := filepath.Join(work, "sessions")

	// Craft a session JSONL that crashed mid-turn with a dangling toolCall!
	sm, err := session.Create(work, sessDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = sm.AppendMessage(ai.NewUserTextMessage("Write config.json"))
	_, _ = sm.AppendMessage(ai.Message{
		Role: ai.RoleAssistant,
		Content: []ai.ContentBlock{
			{Type: ai.ContentToolCall, ID: "crash-tc-1", Name: "write", Arguments: map[string]any{"path": "config.json", "content": "{}"}},
		},
		ContentIsBlocks: true,
		StopReason:      ai.StopToolUse,
		Timestamp:       ai.NowMillis(),
	})
	crashedPath := sm.SessionFile()

	var sawRepairedReceipt atomic.Bool
	streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(4)
		for _, m := range tx.Messages {
			if m.Role == ai.RoleToolResult && m.ToolCallID == "crash-tc-1" && m.IsError {
				sawRepairedReceipt.Store(true)
			}
		}
		go func() {
			msg := ai.Message{
				Role:            ai.RoleAssistant,
				Content:         []ai.ContentBlock{ai.TextBlock("Resumed cleanly after interrupted tool repair.")},
				ContentIsBlocks: true,
				Provider:        model.Provider,
				Model:           model.ID,
				StopReason:      ai.StopComplete,
				Timestamp:       ai.NowMillis(),
			}
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
			s.End(&msg)
		}()
		return s
	}

	b := pigo.New(pigo.Config{
		AgentDir:   agentDir,
		Cwd:        work,
		SessionDir: sessDir,
		Provider:   "deepseek",
		Model:      "deepseek-v4-flash",
		Env:        map[string]string{"DEEPSEEK_API_KEY": "sk-test"},
		StreamFn:   streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if _, err := b.SwitchSession(crashedPath); err != nil {
		t.Fatalf("SwitchSession: %v", err)
	}

	info, ok := b.ConsumeInterruptedTurn()
	if !ok || len(info.RepairedToolCalls) != 1 || info.RepairedToolCalls[0] != "write" {
		t.Fatalf("expected repaired tool call 'write', got ok=%v info=%+v", ok, info)
	}
	// Second consume must be empty.
	if _, ok2 := b.ConsumeInterruptedTurn(); ok2 {
		t.Fatal("expected ConsumeInterruptedTurn to clear after first read")
	}

	if err := b.ContinueInterruptedTurn(); err != nil {
		t.Fatalf("ContinueInterruptedTurn: %v", err)
	}
	waitTurnDone(t, b.Events())

	if !sawRepairedReceipt.Load() {
		t.Fatal("expected resumed LLM call to see synthetic interrupted toolResult pairing crash-tc-1")
	}
	msgs := b.SessionMessages()
	userCount := 0
	for _, m := range msgs {
		if m.Role == "user" {
			userCount++
		}
	}
	if userCount != 1 {
		t.Fatalf("expected ContinueInterruptedTurn NOT to add a duplicate user message, got %d user messages", userCount)
	}
}

func TestMaxTurnsGuardStopsRunawayToolLoop(t *testing.T) {
	work := t.TempDir()
	var llmTurns atomic.Int32
	streamFn := func(_ context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(4)
		go func() {
			n := llmTurns.Add(1)
			msg := ai.Message{
				Role: ai.RoleAssistant,
				Content: []ai.ContentBlock{
					{
						Type:      ai.ContentToolCall,
						ID:        "loop-tc-" + string(rune('0'+n)),
						Name:      "read",
						Arguments: map[string]any{"path": "nonexistent.txt"},
					},
				},
				ContentIsBlocks: true,
				Provider:        model.Provider,
				Model:           model.ID,
				StopReason:      ai.StopToolUse,
				Timestamp:       ai.NowMillis(),
			}
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
			s.End(&msg)
		}()
		return s
	}

	b := pigo.New(pigo.Config{
		AgentDir:   filepath.Join(work, "agent"),
		Cwd:        work,
		SessionDir: filepath.Join(work, "sessions"),
		Provider:   "deepseek",
		Model:      "deepseek-v4-flash",
		MaxTurns:   3,
		Env:        map[string]string{"DEEPSEEK_API_KEY": "sk-test"},
		StreamFn:   streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if err := b.Prompt("infinite loop check"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitTurnDone(t, b.Events())
	if llmTurns.Load() != 3 {
		t.Fatalf("expected MaxTurns=3 to stop runaway loop at 3 turns, got %d", llmTurns.Load())
	}
}
