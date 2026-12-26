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

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/apps"
	"agentlite/internal/mcpserver"
)

func TestScrubDSMLTags_AndSplitChunkStreaming(t *testing.T) {
	raw := "Here is the answer.<｜DSML｜function_calls>\n<｜DSML｜invoke name=\"bash\"><|DSML|parameter name=\"cmd\">ls</|DSML|parameter></｜DSML｜invoke></｜DSML｜function_calls> Keep <div> & x < y."
	got := pigo.ScrubDSMLTags(raw)
	if strings.Contains(got, "DSML") || !strings.Contains(got, "Here is the answer.") || !strings.Contains(got, "Keep <div> & x < y.") {
		t.Fatalf("ScrubDSMLTags unexpected output: %q", got)
	}

	// Verify split-chunk streaming DSML scrubbing AND OnMessageEnd scrubbing.
	streamFn := func(_ context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(16)
		go func() {
			chunks := []string{
				"Hello ",
				"<｜DS",
				"ML｜function_calls>",
				"<|DSML|invoke name=\"read\">",
				"clean world",
				"</｜DS",
				"ML｜function_calls>",
				"!",
			}
			fullRaw := strings.Join(chunks, "")
			msg := ai.Message{
				Role:            ai.RoleAssistant,
				Content:         []ai.ContentBlock{ai.TextBlock(fullRaw)},
				ContentIsBlocks: true,
				API:             model.API,
				Provider:        model.Provider,
				Model:           model.ID,
				StopReason:      ai.StopComplete,
				Timestamp:       ai.NowMillis(),
			}
			for _, ch := range chunks {
				s.Push(ai.AssistantMessageEvent{
					Type:    ai.AssistantEventTextDelta,
					Delta:   ch,
					Partial: &msg,
				})
			}
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
			s.End(&msg)
		}()
		return s
	}

	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		SessionDir:   t.TempDir(),
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "high",
		SystemPrompt: "DSML scrubber test.",
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if err := b.Prompt("test dsml"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	evs := drainTurnDone(t, b.Events(), 5*time.Second)

	var visible strings.Builder
	for _, ev := range evs {
		if ev.Kind == agent.TextDelta {
			if strings.Contains(ev.Text, "DSML") {
				t.Fatalf("leaked DSML tag in TextDelta: %q", ev.Text)
			}
			visible.WriteString(ev.Text)
		}
	}
	if visible.String() != "Hello clean world!" {
		t.Fatalf("visible streamed text = %q, want %q", visible.String(), "Hello clean world!")
	}

	msgs := b.SessionMessages()
	if len(msgs) != 2 || msgs[1].Text != "Hello clean world!" {
		t.Fatalf("persisted assistant message = %+v, want 'Hello clean world!'", msgs)
	}
}

func TestRepairLooseToolJSON_UnitAndLiveExecution(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantKey string
		wantVal string
	}{
		{
			name:    "markdown_json_fence_and_trailing_commas",
			raw:     "```json\n{\n  \"path\": \"src/main.go\",\n  \"tags\": [\"a\", \"b\", ],\n}\n```",
			wantKey: "path",
			wantVal: "src/main.go",
		},
		{
			name:    "single_missing_trailing_brace",
			raw:     `{"command": "echo ok", "note": "keep ,} inside string"`,
			wantKey: "note",
			wantVal: "keep ,} inside string",
		},
		{
			name:    "unclosed_fence_and_missing_brace",
			raw:     "```json\n{\"query\": \"deepseek v4\",",
			wantKey: "query",
			wantVal: "deepseek v4",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, parsed, err := pigo.RepairLooseToolJSON(tc.raw)
			if err != nil {
				t.Fatalf("RepairLooseToolJSON(%q) error: %v", tc.raw, err)
			}
			if got, _ := parsed[tc.wantKey].(string); got != tc.wantVal {
				t.Fatalf("parsed[%q] = %q, want %q (all=%+v)", tc.wantKey, got, tc.wantVal, parsed)
			}
		})
	}

	// End-to-end Backend test: malformed tool call JSON with fence + trailing comma + missing `}`
	// fails ai.ParseToolCallArguments, gets auto-repaired by streamArmor, and executes `read`!
	cwd := t.TempDir()
	targetPath := filepath.Join(cwd, "note.txt")
	if err := os.WriteFile(targetPath, []byte("REPAIRED_TOOL_CALL_SUCCESS\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var step atomic.Int32
	var toolOutputSeen string
	streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(8)
		n := step.Add(1)
		go func() {
			if n == 1 {
				malformedRaw := "```json\n{\"path\": \"" + filepath.ToSlash(targetPath) + "\", "
				args, argErr := ai.ParseToolCallArguments(malformedRaw)
				if argErr == "" {
					// Ensure we are genuinely exercising broken JSON that pi-go rejected!
					argErr = "unexpected end of JSON input\n\nReceived arguments:\n" + malformedRaw
				}
				tc := ai.ContentBlock{
					Type:           ai.ContentToolCall,
					ID:             "tc-malformed-1",
					Name:           "read",
					Arguments:      args,
					ArgumentsError: argErr,
				}
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{tc},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopToolUse,
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
				s.End(&msg)
				return
			}
			for _, m := range tx.Messages {
				if m.Role == ai.RoleToolResult && m.ToolCallID == "tc-malformed-1" {
					toolOutputSeen = m.TextContent()
				}
			}
			msg := ai.Message{
				Role:            ai.RoleAssistant,
				Content:         []ai.ContentBlock{ai.TextBlock("done")},
				ContentIsBlocks: true,
				API:             model.API,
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
		AgentDir:     t.TempDir(),
		Cwd:          cwd,
		NoSession:    true,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Loose JSON repair test.",
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if err := b.Prompt("read note.txt"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	drainTurnDone(t, b.Events(), 5*time.Second)

	if !strings.Contains(toolOutputSeen, "REPAIRED_TOOL_CALL_SUCCESS") {
		t.Fatalf("expected malformed tool call JSON to be repaired and executed, got tool result: %q", toolOutputSeen)
	}
}

func TestCircuitBreaker_ConsecutiveErrorsAndIdenticalRepeatsAndTurnReset(t *testing.T) {
	cwd := t.TempDir()
	missingFile := filepath.Join(cwd, "does_not_exist.txt")
	okFile := filepath.Join(cwd, "static.txt")
	if err := os.WriteFile(okFile, []byte("STATIC_PAYLOAD\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("blocks_after_3_consecutive_errors_and_resets_next_user_turn", func(t *testing.T) {
		var step atomic.Int32
		var fourthAttemptResult string
		var turn2AttemptIsErr bool
		var turn2AttemptResult string

		streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
			s := ai.NewEventStream(8)
			n := step.Add(1)
			go func() {
				switch n {
				case 1, 2, 3, 4:
					tc := ai.ToolCallBlock("err-call-"+string(rune('0'+n)), "read", map[string]any{"path": missingFile})
					msg := ai.Message{
						Role:            ai.RoleAssistant,
						Content:         []ai.ContentBlock{tc},
						ContentIsBlocks: true,
						API:             model.API,
						Provider:        model.Provider,
						Model:           model.ID,
						StopReason:      ai.StopToolUse,
						Timestamp:       ai.NowMillis(),
					}
					s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
					s.End(&msg)
				case 5:
					for _, m := range tx.Messages {
						if m.Role == ai.RoleToolResult && m.ToolCallID == "err-call-4" {
							fourthAttemptResult = m.TextContent()
						}
					}
					msg := ai.Message{
						Role:            ai.RoleAssistant,
						Content:         []ai.ContentBlock{ai.TextBlock("stopping after breaker")},
						ContentIsBlocks: true,
						API:             model.API,
						Provider:        model.Provider,
						Model:           model.ID,
						StopReason:      ai.StopComplete,
						Timestamp:       ai.NowMillis(),
					}
					s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
					s.End(&msg)
				case 6:
					// Turn 2: after user creates the file, identical tool call must NOT be blocked!
					tc := ai.ToolCallBlock("turn2-call-1", "read", map[string]any{"path": missingFile})
					msg := ai.Message{
						Role:            ai.RoleAssistant,
						Content:         []ai.ContentBlock{tc},
						ContentIsBlocks: true,
						API:             model.API,
						Provider:        model.Provider,
						Model:           model.ID,
						StopReason:      ai.StopToolUse,
						Timestamp:       ai.NowMillis(),
					}
					s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
					s.End(&msg)
				default:
					for _, m := range tx.Messages {
						if m.Role == ai.RoleToolResult && m.ToolCallID == "turn2-call-1" {
							turn2AttemptIsErr = m.IsError
							turn2AttemptResult = m.TextContent()
						}
					}
					msg := ai.Message{
						Role:            ai.RoleAssistant,
						Content:         []ai.ContentBlock{ai.TextBlock("turn 2 ok")},
						ContentIsBlocks: true,
						API:             model.API,
						Provider:        model.Provider,
						Model:           model.ID,
						StopReason:      ai.StopComplete,
						Timestamp:       ai.NowMillis(),
					}
					s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
					s.End(&msg)
				}
			}()
			return s
		}

		b := pigo.New(pigo.Config{
			AgentDir:     t.TempDir(),
			Cwd:          cwd,
			NoSession:    true,
			Provider:     "deepseek",
			Model:        "deepseek-v4-flash",
			Thinking:     "low",
			SystemPrompt: "Circuit breaker error threshold test.",
			StreamFn:     streamFn,
		})
		if err := b.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer b.Close()

		if err := b.Prompt("turn 1"); err != nil {
			t.Fatalf("Prompt 1: %v", err)
		}
		drainTurnDone(t, b.Events(), 5*time.Second)

		if fourthAttemptResult != pigo.CircuitBreakerBlockReason {
			t.Fatalf("expected 4th identical failing call blocked with %q, got %q",
				pigo.CircuitBreakerBlockReason, fourthAttemptResult)
		}

		// Create the file before Turn 2 and verify circuit breaker reset cleanly on new user prompt!
		if err := os.WriteFile(missingFile, []byte("NOW_CREATED_OK\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := b.Prompt("turn 2 retry"); err != nil {
			t.Fatalf("Prompt 2: %v", err)
		}
		drainTurnDone(t, b.Events(), 5*time.Second)

		if turn2AttemptIsErr || !strings.Contains(turn2AttemptResult, "NOW_CREATED_OK") {
			t.Fatalf("expected circuit breaker reset on Turn 2, got isErr=%v result=%q", turn2AttemptIsErr, turn2AttemptResult)
		}
	})

	t.Run("blocks_after_6_identical_outputs", func(t *testing.T) {
		var step atomic.Int32
		var seventhResult string

		streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
			s := ai.NewEventStream(8)
			n := step.Add(1)
			go func() {
				if n <= 7 {
					tc := ai.ToolCallBlock("rep-call-"+string(rune('0'+n)), "read", map[string]any{"path": okFile})
					msg := ai.Message{
						Role:            ai.RoleAssistant,
						Content:         []ai.ContentBlock{tc},
						ContentIsBlocks: true,
						API:             model.API,
						Provider:        model.Provider,
						Model:           model.ID,
						StopReason:      ai.StopToolUse,
						Timestamp:       ai.NowMillis(),
					}
					s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
					s.End(&msg)
					return
				}
				for _, m := range tx.Messages {
					if m.Role == ai.RoleToolResult && m.ToolCallID == "rep-call-7" {
						seventhResult = m.TextContent()
					}
				}
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("settled")},
					ContentIsBlocks: true,
					API:             model.API,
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
			AgentDir:     t.TempDir(),
			Cwd:          cwd,
			NoSession:    true,
			Provider:     "deepseek",
			Model:        "deepseek-v4-flash",
			Thinking:     "low",
			SystemPrompt: "Circuit breaker identical output test.",
			StreamFn:     streamFn,
		})
		if err := b.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer b.Close()

		if err := b.Prompt("read repeatedly"); err != nil {
			t.Fatalf("Prompt: %v", err)
		}
		drainTurnDone(t, b.Events(), 5*time.Second)

		if seventhResult != pigo.CircuitBreakerBlockReason {
			t.Fatalf("expected 7th identical successful call blocked with %q, got %q",
				pigo.CircuitBreakerBlockReason, seventhResult)
		}
	})
}

func TestDegenerateRepetitionWatchdog_AutoAbortsAndEmitsError(t *testing.T) {
	// 112-rune non-trivial reasoning block repeated 6 times back-to-back.
	thoughtUnit := "Wait, let me re-verify the exact migration schema checksum before proceeding so we never corrupt user records. "
	if len([]rune(thoughtUnit)) < 96 {
		t.Fatalf("thoughtUnit must be >=96 runes, got %d", len([]rune(thoughtUnit)))
	}
	if !pigo.DetectDegenerateRepetition(strings.Repeat(thoughtUnit, 5), 96, 5) {
		t.Fatalf("expected DetectDegenerateRepetition == true for 5x >=96-rune repeat")
	}
	if pigo.DetectDegenerateRepetition(strings.Repeat("=", 600), 96, 5) {
		t.Fatalf("expected DetectDegenerateRepetition == false for single-char divider")
	}

	var callNum atomic.Int32
	streamFn := func(ctx context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(16)
		n := callNum.Add(1)
		go func() {
			if n == 1 {
				partial := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.ThinkingBlock("", "")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					Timestamp:       ai.NowMillis(),
				}
				for i := 0; i < 20; i++ {
					select {
					case <-ctx.Done():
						return
					default:
					}
					s.Push(ai.AssistantMessageEvent{
						Type:    ai.AssistantEventThinkingDelta,
						Delta:   thoughtUnit,
						Partial: &partial,
					})
					time.Sleep(5 * time.Millisecond)
				}
				return
			}
			msg := ai.Message{
				Role:            ai.RoleAssistant,
				Content:         []ai.ContentBlock{ai.TextBlock("recovered cleanly")},
				ContentIsBlocks: true,
				API:             model.API,
				Provider:        model.Provider,
				Model:           model.ID,
				StopReason:      ai.StopComplete,
				Timestamp:       ai.NowMillis(),
			}
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: "recovered cleanly", Partial: &msg})
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
			s.End(&msg)
		}()
		return s
	}

	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		NoSession:    true,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "high",
		SystemPrompt: "Repetition loop watchdog test.",
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if err := b.Prompt("trigger reasoning loop"); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	evs := drainTurnDone(t, b.Events(), 5*time.Second)

	sawLoopErr := false
	for _, ev := range evs {
		if ev.Kind == agent.Error && strings.Contains(strings.ToLower(ev.Text), "loop") {
			sawLoopErr = true
		}
	}
	if !sawLoopErr {
		t.Fatalf("expected recoverable agent.Error explaining reasoning loop break, got events: %+v", evs)
	}

	// Backend must remain healthy and recover cleanly on the next user turn!
	if err := b.Prompt("follow up after loop break"); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	evs2 := drainTurnDone(t, b.Events(), 5*time.Second)
	var reply strings.Builder
	for _, ev := range evs2 {
		if ev.Kind == agent.TextDelta {
			reply.WriteString(ev.Text)
		}
	}
	if reply.String() != "recovered cleanly" {
		t.Fatalf("expected backend recovery after loop break, got %q", reply.String())
	}
}

func TestStreamStallWatchdog_CancelsHungStreamAndPausesDuringHITLConfirm(t *testing.T) {
	t.Run("cancels_hung_stream_cleanly", func(t *testing.T) {
		var turn atomic.Int32
		var streamCtxCancelled atomic.Bool

		streamFn := func(ctx context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
			s := ai.NewEventStream(4)
			n := turn.Add(1)
			go func() {
				if n == 1 {
					// Simulate completely hung SSE connection emitting 0 tokens.
					<-ctx.Done()
					streamCtxCancelled.Store(true)
					return
				}
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("back online")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: "back online", Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
			}()
			return s
		}

		b := pigo.New(pigo.Config{
			AgentDir:           t.TempDir(),
			Cwd:                t.TempDir(),
			NoSession:          true,
			Provider:           "deepseek",
			Model:              "deepseek-v4-flash",
			Thinking:           "low",
			SystemPrompt:       "Stall watchdog test.",
			StreamFn:           streamFn,
			StreamStallTimeout: 90 * time.Millisecond,
		})
		if err := b.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer b.Close()

		if err := b.Prompt("hang stream"); err != nil {
			t.Fatalf("Prompt 1: %v", err)
		}
		evs := drainTurnDone(t, b.Events(), 3*time.Second)

		sawStallErr := false
		for _, ev := range evs {
			if ev.Kind == agent.Error && strings.Contains(strings.ToLower(ev.Text), "stall") {
				sawStallErr = true
			}
		}
		if !sawStallErr || !streamCtxCancelled.Load() {
			t.Fatalf("expected stall error + cancelled stream ctx (sawErr=%v cancelled=%v), events=%+v",
				sawStallErr, streamCtxCancelled.Load(), evs)
		}

		// Next turn must work normally.
		if err := b.Prompt("recover"); err != nil {
			t.Fatalf("Prompt 2: %v", err)
		}
		evs2 := drainTurnDone(t, b.Events(), 3*time.Second)
		var text strings.Builder
		for _, ev := range evs2 {
			if ev.Kind == agent.TextDelta {
				text.WriteString(ev.Text)
			}
		}
		if text.String() != "back online" {
			t.Fatalf("expected recovery after stall, got %q", text.String())
		}
	})

	t.Run("pauses_during_long_tool_and_hitl_confirm_card", func(t *testing.T) {
		data, _, ui, srv := newTestMCP(t)
		added, _, err := data.Todos.Add(apps.NewTodo{Title: "Delete with confirm wait"})
		if err != nil || len(added) != 1 {
			t.Fatalf("seed todo: %v", err)
		}
		// Simulate user taking 220ms (> 3x the 70ms StreamStallTimeout!) to approve the confirm card.
		confirmCalled := atomic.Bool{}
		slowConfirmSrv := mcpserver.New(data, nil, &slowConfirmUI{
			stubUI: ui,
			delay:  220 * time.Millisecond,
			called: &confirmCalled,
		})

		var step atomic.Int32
		streamFn := func(_ context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
			s := ai.NewEventStream(8)
			n := step.Add(1)
			go func() {
				if n == 1 {
					tc := ai.ToolCallBlock("tc-del-confirm", "mcp__lite__todo_delete", map[string]any{
						"ids": []any{added[0].ID},
					})
					msg := ai.Message{
						Role:            ai.RoleAssistant,
						Content:         []ai.ContentBlock{tc},
						ContentIsBlocks: true,
						API:             model.API,
						Provider:        model.Provider,
						Model:           model.ID,
						StopReason:      ai.StopToolUse,
						Timestamp:       ai.NowMillis(),
					}
					s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
					s.End(&msg)
					return
				}
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("confirmed and deleted")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: "confirmed and deleted", Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
			}()
			return s
		}
		_ = srv

		b := pigo.New(pigo.Config{
			AgentDir:           t.TempDir(),
			Cwd:                t.TempDir(),
			NoSession:          true,
			Provider:           "deepseek",
			Model:              "deepseek-v4-flash",
			Thinking:           "low",
			SystemPrompt:       "HITL confirm pause test.",
			LiteServer:         slowConfirmSrv.CoreMCP(),
			StreamFn:           streamFn,
			StreamStallTimeout: 70 * time.Millisecond,
		})
		if err := b.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer b.Close()

		if err := b.Prompt("delete todo"); err != nil {
			t.Fatalf("Prompt: %v", err)
		}
		evs := drainTurnDone(t, b.Events(), 5*time.Second)

		if !confirmCalled.Load() {
			t.Fatalf("expected HITL Confirm to be invoked")
		}
		var reply strings.Builder
		for _, ev := range evs {
			if ev.Kind == agent.Error {
				t.Fatalf("HITL confirm wait falsely triggered error/stall: %+v", ev)
			}
			if ev.Kind == agent.TextDelta {
				reply.WriteString(ev.Text)
			}
		}
		if reply.String() != "confirmed and deleted" {
			t.Fatalf("expected 'confirmed and deleted', got %q", reply.String())
		}
	})
}

type slowConfirmUI struct {
	*stubUI
	delay  time.Duration
	called *atomic.Bool
}

func (u *slowConfirmUI) Confirm(ctx context.Context, _ mcpserver.ConfirmRequest) bool {
	u.called.Store(true)
	select {
	case <-time.After(u.delay):
		return true
	case <-ctx.Done():
		return false
	}
}

func TestToolArgsRunaway_AbortsStreamBeforeToolRuns(t *testing.T) {
	var callNum atomic.Int32
	streamFn := func(ctx context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(16)
		n := callNum.Add(1)
		go func() {
			if n == 1 {
				partial := ai.Message{
					Role: ai.RoleAssistant,
					Content: []ai.ContentBlock{{
						Type:      ai.ContentToolCall,
						ID:        "tc-runaway-1",
						Name:      "write",
						Arguments: map[string]any{},
					}},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventToolCallStart, Partial: &partial})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventToolCallDelta, Delta: `{"path": "out.txt", "content": "`, Partial: &partial})
				unit := "garbage-row-repeat; "
				for i := 0; i < 4000; i++ {
					select {
					case <-ctx.Done():
						return
					default:
					}
					s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventToolCallDelta, Delta: unit, Partial: &partial})
				}
				return
			}
			msg := ai.Message{
				Role:            ai.RoleAssistant,
				Content:         []ai.ContentBlock{ai.TextBlock("recovered cleanly")},
				ContentIsBlocks: true,
				API:             model.API,
				Provider:        model.Provider,
				Model:           model.ID,
				StopReason:      ai.StopComplete,
				Timestamp:       ai.NowMillis(),
			}
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: "recovered cleanly", Partial: &msg})
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
			s.End(&msg)
		}()
		return s
	}

	cwd := t.TempDir()
	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          cwd,
		NoSession:    true,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Tool-argument runaway test.",
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if err := b.Prompt("write a file"); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	evs := drainTurnDone(t, b.Events(), 5*time.Second)
	sawRunaway := false
	for _, ev := range evs {
		if ev.Kind == agent.Error && strings.Contains(ev.Text, "Tool-argument runaway") {
			sawRunaway = true
		}
	}
	if !sawRunaway {
		t.Fatalf("expected agent.Error for tool-argument runaway, got events: %+v", evs)
	}
	if _, err := os.Stat(filepath.Join(cwd, "out.txt")); !os.IsNotExist(err) {
		t.Fatalf("runaway tool call must not run: stat err=%v", err)
	}

	if err := b.Prompt("follow up after runaway"); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	evs2 := drainTurnDone(t, b.Events(), 5*time.Second)
	var reply strings.Builder
	for _, ev := range evs2 {
		if ev.Kind == agent.TextDelta {
			reply.WriteString(ev.Text)
		}
	}
	if reply.String() != "recovered cleanly" {
		t.Fatalf("expected recovery after runaway abort, got %q", reply.String())
	}
}
