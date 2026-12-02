package pigo_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pi-go/pkg/ai"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
	"agentlite/internal/store"
)

type stubUI struct {
	mu          sync.Mutex
	chips       []capability.Chip
	confirmCh   chan mcpserver.ConfirmRequest
	confirmResp bool
}

func (u *stubUI) ShowChips(chips []capability.Chip) {
	u.mu.Lock()
	u.chips = append([]capability.Chip(nil), chips...)
	u.mu.Unlock()
}
func (u *stubUI) OpenFragment(id string, _ map[string]string) (string, string, error) {
	return id + "-1", "ok", nil
}
func (u *stubUI) UpdateFragment(_ string, _ map[string]string) (string, error) { return "ok", nil }
func (u *stubUI) CloseFragment(_ string) error                                 { return nil }
func (u *stubUI) ShowCard(_ card.Card)                                         {}
func (u *stubUI) CopyText(_ string) error                                      { return nil }
func (u *stubUI) BeforeTool(_ context.Context, _ string, _ []byte) func(string, bool) {
	return func(string, bool) {}
}
func (u *stubUI) Confirm(ctx context.Context, req mcpserver.ConfirmRequest) bool {
	if u.confirmCh != nil {
		select {
		case u.confirmCh <- req:
		default:
		}
		<-ctx.Done()
		return false
	}
	return u.confirmResp
}

func newTestMCP(t *testing.T) (*apps.Data, *capability.Registry, *stubUI, *mcpserver.Server) {
	t.Helper()
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatalf("apps.Open: %v", err)
	}
	reg := capability.New()
	ui := &stubUI{}
	srv := mcpserver.New(data, reg, ui)
	return data, reg, ui, srv
}

func TestInProcessMCPToolCallAndSandbox(t *testing.T) {
	data, _, ui, srv := newTestMCP(t)

	var seenTools []string
	var turn atomic.Int32
	streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(16)
		go func() {
			n := turn.Add(1)
			if n == 1 {
				for _, m := range tx.Messages {
					for _, tool := range m.ToolsAdded {
						seenTools = append(seenTools, tool.Name)
					}
				}
				tc1 := ai.ToolCallBlock("tc_add", "mcp__lite__todo_add", map[string]any{
					"items": []any{map[string]any{"title": "Ship Phase 0"}},
				})
				tc2 := ai.ToolCallBlock("tc_chips", "mcp__lite__show_chips", map[string]any{
					"chips": []any{map[string]any{"id": "todo:list"}},
				})
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{tc1, tc2},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopToolUse,
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventThinkingDelta, Delta: "adding todo", Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
				s.End(&msg)
				return
			}
			reply := "Added your task."
			msg := ai.Message{
				Role:            ai.RoleAssistant,
				Content:         []ai.ContentBlock{ai.TextBlock(reply)},
				ContentIsBlocks: true,
				API:             model.API,
				Provider:        model.Provider,
				Model:           model.ID,
				StopReason:      ai.StopComplete,
				Timestamp:       ai.NowMillis(),
			}
			s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: reply, Partial: &msg})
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
		Thinking:     "low",
		SystemPrompt: "Test prompt.",
		LiteServer:   srv.MCP(),
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if b.Status() != agent.Ready {
		t.Fatalf("status = %s, want ready", b.Status())
	}

	if err := b.Prompt("add a task to ship phase 0"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	var gotText, gotThink strings.Builder
	var toolStarts, toolEnds []string
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-b.Events():
			switch ev.Kind {
			case agent.TextDelta:
				gotText.WriteString(ev.Text)
			case agent.ThinkDelta:
				gotThink.WriteString(ev.Text)
			case agent.ToolStart:
				toolStarts = append(toolStarts, ev.Tool)
			case agent.ToolEnd:
				if ev.IsError {
					t.Errorf("tool %s returned error: %s", ev.Tool, ev.Result)
				}
				toolEnds = append(toolEnds, ev.Tool)
			case agent.TurnDone:
				if ev.Aborted {
					t.Fatalf("unexpected abort")
				}
				goto done
			}
		case <-deadline:
			t.Fatalf("timed out waiting for TurnDone")
		}
	}
done:
	if gotText.String() != "Added your task." {
		t.Errorf("text = %q, want %q", gotText.String(), "Added your task.")
	}
	if gotThink.String() != "adding todo" {
		t.Errorf("think = %q, want %q", gotThink.String(), "adding todo")
	}
	// Verify sandbox: no built-in coding tools (read/bash/edit/write) and no clipboard-history reader.
	if len(seenTools) == 0 {
		t.Fatalf("expected mcp__lite__* tools to be declared to model, got 0")
	}
	for _, name := range seenTools {
		if !strings.HasPrefix(name, "mcp__lite__") {
			t.Errorf("unexpected non-lite tool exposed to model: %q", name)
		}
		if name != "mcp__lite__clip_copy" && strings.Contains(name, "clip") {
			t.Errorf("clipboard history reader must never be exposed to model: %q", name)
		}
	}
	// Verify prefix stripping on emitted events.
	starts := strings.Join(toolStarts, ",")
	if !strings.Contains(starts, "todo_add") || !strings.Contains(starts, "show_chips") {
		t.Errorf("expected trimmed tool names todo_add & show_chips in ToolStart, got %v", toolStarts)
	}
	if len(toolEnds) != 2 {
		t.Errorf("expected 2 ToolEnd events, got %v", toolEnds)
	}
	// Verify real side effects in apps.Data and UI.
	todos := data.Todos.List("open")
	if len(todos) != 1 || todos[0].Title != "Ship Phase 0" {
		t.Errorf("unexpected todos: %+v", todos)
	}
	ui.mu.Lock()
	gotChips := len(ui.chips)
	ui.mu.Unlock()
	if gotChips != 1 {
		t.Errorf("expected 1 chip shown, got %d", gotChips)
	}
}

func TestBlockingConfirmAbortAndLifecycle(t *testing.T) {
	data, _, ui, srv := newTestMCP(t)
	added, _, err := data.Todos.Add(apps.NewTodo{Title: "Keep me"})
	if err != nil || len(added) != 1 {
		t.Fatalf("seed todo: %v", err)
	}
	ui.confirmCh = make(chan mcpserver.ConfirmRequest, 1)

	var turn atomic.Int32
	streamFn := func(_ context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(8)
		go func() {
			if turn.Add(1) > 1 {
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("stopped")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
				return
			}
			tc := ai.ToolCallBlock("tc_del", "mcp__lite__todo_delete", map[string]any{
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
		}()
		return s
	}

	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		NoSession:    true,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "low",
		SystemPrompt: "Test prompt.",
		LiteServer:   srv.MCP(),
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if err := b.Prompt("delete my todo"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	select {
	case <-ui.confirmCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for confirm prompt")
	}

	if err := b.Abort(); err != nil {
		t.Fatalf("Abort: %v", err)
	}

	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-b.Events():
			if ev.Kind == agent.TurnDone {
				if !ev.Aborted {
					t.Errorf("expected TurnDone.Aborted = true")
				}
				goto afterAbort
			}
		case <-deadline:
			t.Fatalf("timed out waiting for aborted TurnDone")
		}
	}
afterAbort:
	if len(data.Todos.List("open")) != 1 {
		t.Fatalf("todo was deleted despite abort")
	}

	// Verify SetModel, NewSession, SetEnv, and Restart all work cleanly.
	if err := b.SetModel("deepseek-v4-pro", "off"); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	if err := b.NewSession(); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	b.SetEnv("DEEPSEEK_API_KEY", "sk-test-placeholder-0000000000")
	if err := b.Restart(); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if b.Status() != agent.Ready {
		t.Fatalf("status after restart = %s, want ready", b.Status())
	}
}

// TestLiveDeepSeekEndToEnd runs a real end-to-end check against the official
// DeepSeek API over pi-go's in-process runtime and in-memory MCP server.
// Skipped unless LIVE=1 and DEEPSEEK_API_KEY are set in the environment.
func TestLiveDeepSeekEndToEnd(t *testing.T) {
	if os.Getenv("LIVE") != "1" {
		t.Skip("set LIVE=1 to run live DeepSeek tests")
	}
	key := os.Getenv("DEEPSEEK_API_KEY")
	if key == "" {
		t.Skip("DEEPSEEK_API_KEY not set")
	}
	model := os.Getenv("LIVE_MODEL")
	if model == "" {
		model = "deepseek-v4-flash"
	}

	rawPrompt, err := os.ReadFile(filepath.Join("..", "..", "..", "SYSTEM.md"))
	if err != nil {
		t.Fatalf("read SYSTEM.md: %v", err)
	}

	for _, thinking := range []string{"low", "off"} {
		t.Run("thinking="+thinking, func(t *testing.T) {
			data, reg, ui, srv := newTestMCP(t)
			promptText := strings.Replace(string(rawPrompt), "{{capabilities}}", reg.SystemList(), 1)

			b := pigo.New(pigo.Config{
				AgentDir:     t.TempDir(),
				Cwd:          t.TempDir(),
				NoSession:    true,
				Provider:     "deepseek",
				Model:        model,
				Thinking:     thinking,
				SystemPrompt: promptText,
				Env:          map[string]string{"DEEPSEEK_API_KEY": key},
				LiteServer:   srv.MCP(),
			})
			startAt := time.Now()
			if err := b.Start(); err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer b.Close()
			t.Logf("in-process startup: %v", time.Since(startAt))

			runTurn := func(msg string) (reply string, ttft, total time.Duration, tools []string, errs []string) {
				t0 := time.Now()
				if err := b.Prompt(msg); err != nil {
					t.Fatalf("Prompt(%q): %v", msg, err)
				}
				var sb strings.Builder
				deadline := time.After(45 * time.Second)
				for {
					select {
					case ev := <-b.Events():
						switch ev.Kind {
						case agent.ThinkDelta:
							if ttft == 0 {
								ttft = time.Since(t0)
							}
						case agent.TextDelta:
							if ttft == 0 {
								ttft = time.Since(t0)
							}
							sb.WriteString(ev.Text)
						case agent.ToolStart:
							if ttft == 0 {
								ttft = time.Since(t0)
							}
							tools = append(tools, ev.Tool)
						case agent.ToolEnd:
							if ev.IsError {
								errs = append(errs, ev.Tool+": "+ev.Result)
							}
						case agent.Error:
							errs = append(errs, "agent error: "+ev.Text)
						case agent.TurnDone:
							return strings.TrimSpace(sb.String()), ttft, time.Since(t0), tools, errs
						}
					case <-deadline:
						t.Fatalf("timed out waiting for TurnDone on %q", msg)
					}
				}
			}

			// 1) Scenario 2: "hello" -> short reply + show_chips
			reply1, ttft1, total1, tools1, errs1 := runTurn("[context]\nnow: 2026-12-02T10:50\n[/context]\nhello")
			ui.mu.Lock()
			chips1 := append([]capability.Chip(nil), ui.chips...)
			ui.mu.Unlock()
			t.Logf("turn1(hello): ttft=%v total=%v tools=%v chips=%d errs=%v reply=%q", ttft1, total1, tools1, len(chips1), errs1, reply1)
			if len(errs1) > 0 {
				t.Errorf("turn1 errors: %v", errs1)
			}
			if reply1 == "" {
				t.Errorf("turn1 empty reply")
			}
			if len(chips1) == 0 {
				t.Errorf("turn1 expected show_chips to be called, got 0 chips (tools=%v)", tools1)
			}

			// 2) Write action: add a real todo via in-memory MCP
			reply2, ttft2, total2, tools2, errs2 := runTurn("[context]\nnow: 2026-12-02T10:51\n[/context]\n帮我加一条待办：验收 pi-go 真实 DeepSeek 联调")
			todos := data.Todos.List("open")
			t.Logf("turn2(todo_add): ttft=%v total=%v tools=%v todos=%d errs=%v reply=%q", ttft2, total2, tools2, len(todos), errs2, reply2)
			if len(errs2) > 0 {
				t.Errorf("turn2 errors: %v", errs2)
			}
			if len(todos) == 0 {
				t.Errorf("turn2 expected todo to be created via todo_add, got 0 todos (tools=%v)", tools2)
			}
		})
	}
}
