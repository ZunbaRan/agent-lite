package pigo_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pi-go/pkg/ai"
	"pi-go/pkg/session"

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
	// Verify built-in tools (read/bash/edit/write), ext/bgproc tools, and mcp__lite__*
	// tools are exposed, while clipboard-history readers remain absent.
	if len(seenTools) == 0 {
		t.Fatalf("expected tools to be declared to model, got 0")
	}
	allowedBuiltins := map[string]bool{
		"read": true, "bash": true, "edit": true, "write": true, "subagent": true,
		"bg_proc_start": true, "bg_proc_status": true, "bg_proc_logs": true, "bg_proc_stop": true,
	}
	seenBuiltins := map[string]bool{}
	seenLite := 0
	for _, name := range seenTools {
		if allowedBuiltins[name] {
			seenBuiltins[name] = true
			continue
		}
		if !strings.HasPrefix(name, "mcp__lite__") {
			t.Errorf("unexpected tool exposed to model: %q", name)
		}
		seenLite++
		if name != "mcp__lite__clip_copy" && strings.Contains(name, "clip") {
			t.Errorf("clipboard history reader must never be exposed to model: %q", name)
		}
	}
	if seenLite == 0 {
		t.Errorf("expected mcp__lite__* tools to be declared to model")
	}
	for req := range allowedBuiltins {
		if !seenBuiltins[req] {
			t.Errorf("expected built-in tool %q to be exposed to model, saw %v", req, seenTools)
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

func TestBackgroundDelegationConcurrentChatAndWakeup(t *testing.T) {
	data, _, _, srv := newTestMCP(t)
	bgDir := t.TempDir()
	srv.SetBGArtifactDir(bgDir)

	workerStarted := make(chan struct{})
	releaseWorker := make(chan struct{})
	var workerOnce sync.Once
	var workerSawNonLiteTool atomic.Bool
	var wakeupReadReport atomic.Bool

	streamFn := func(ctx context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(16)
		go func() {
			msgText := func(m ai.Message) string {
				if m.ContentIsBlocks {
					var b strings.Builder
					for _, blk := range m.Content {
						if blk.Type == ai.ContentText {
							b.WriteString(blk.Text)
						}
					}
					return b.String()
				}
				return m.RawText
			}
			isWorker := false
			for _, m := range tx.Messages {
				if m.Role == ai.RoleSystem {
					if strings.Contains(m.RawText, "autonomous background worker") {
						isWorker = true
					}
					for _, sec := range m.Sections {
						if sec != nil && strings.Contains(*sec, "autonomous background worker") {
							isWorker = true
						}
					}
				}
			}
			lastMsg := tx.Messages[len(tx.Messages)-1]

			if isWorker {
				workerOnce.Do(func() { close(workerStarted) })
				// Verify worker exposes built-in tools (read/bash/edit/write) and mcp__lite__* tools only.
				workerBuiltins := map[string]bool{"read": true, "bash": true, "edit": true, "write": true}
				for _, m := range tx.Messages {
					for _, tl := range m.ToolsAdded {
						if !strings.HasPrefix(tl.Name, "mcp__lite__") && !workerBuiltins[tl.Name] {
							workerSawNonLiteTool.Store(true)
						}
					}
				}
				if lastMsg.Role == ai.RoleUser {
					// Hold worker until main session completes a concurrent foreground chat turn!
					select {
					case <-releaseWorker:
					case <-ctx.Done():
						return
					}
					tc := ai.ToolCallBlock("w_note", "mcp__lite__note_add", map[string]any{
						"text": "Deep Review Notes\nSynthesized in background worker.",
					})
					msg := ai.Message{
						Role: ai.RoleAssistant, Content: []ai.ContentBlock{tc}, ContentIsBlocks: true,
						API: model.API, Provider: model.Provider, Model: model.ID,
						StopReason: ai.StopToolUse, Timestamp: ai.NowMillis(),
					}
					s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
					s.End(&msg)
					return
				}
				report := "# Weekly Deep Review\n\n- Completed analysis in background.\n- Saved summary note."
				msg := ai.Message{
					Role: ai.RoleAssistant, Content: []ai.ContentBlock{ai.TextBlock(report)}, ContentIsBlocks: true,
					API: model.API, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopComplete, Timestamp: ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: report, Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
				return
			}

			// Main Personal Agent session logic:
			lastText := msgText(lastMsg)

			switch {
			case lastMsg.Role == ai.RoleUser && strings.Contains(lastText, "后台做一份深度复盘"):
				tc := ai.ToolCallBlock("m_dispatch", "bg_task_dispatch", map[string]any{
					"title":  "Weekly Deep Review",
					"prompt": "Save a background note and produce a weekly deep review report.",
				})
				msg := ai.Message{
					Role: ai.RoleAssistant, Content: []ai.ContentBlock{tc}, ContentIsBlocks: true,
					API: model.API, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopToolUse, Timestamp: ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
				s.End(&msg)
				return

			case lastMsg.Role == ai.RoleToolResult && lastMsg.ToolName == "bg_task_dispatch":
				reply := "已交给后台处理，你随时可以继续跟我聊。"
				msg := ai.Message{
					Role: ai.RoleAssistant, Content: []ai.ContentBlock{ai.TextBlock(reply)}, ContentIsBlocks: true,
					API: model.API, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopComplete, Timestamp: ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: reply, Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
				return

			case lastMsg.Role == ai.RoleUser && strings.Contains(lastText, "买牛奶"):
				tc := ai.ToolCallBlock("m_todo", "mcp__lite__todo_add", map[string]any{
					"items": []any{map[string]any{"title": "买牛奶"}},
				})
				msg := ai.Message{
					Role: ai.RoleAssistant, Content: []ai.ContentBlock{tc}, ContentIsBlocks: true,
					API: model.API, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopToolUse, Timestamp: ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
				s.End(&msg)
				return

			case lastMsg.Role == ai.RoleToolResult && lastMsg.ToolName == "mcp__lite__todo_add":
				reply := "已记下：买牛奶。"
				msg := ai.Message{
					Role: ai.RoleAssistant, Content: []ai.ContentBlock{ai.TextBlock(reply)}, ContentIsBlocks: true,
					API: model.API, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopComplete, Timestamp: ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: reply, Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
				return

			case lastMsg.Role != ai.RoleToolResult && strings.Contains(lastText, "bg-1"):
				// Autonomous reactive wakeup from bgworker! Read deliverable via bg_task_read.
				tc := ai.ToolCallBlock("m_read", "mcp__lite__bg_task_read", map[string]any{
					"task_id": "bg-1",
				})
				msg := ai.Message{
					Role: ai.RoleAssistant, Content: []ai.ContentBlock{tc}, ContentIsBlocks: true,
					API: model.API, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopToolUse, Timestamp: ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
				s.End(&msg)
				return

			case lastMsg.Role == ai.RoleToolResult && lastMsg.ToolName == "mcp__lite__bg_task_read":
				if strings.Contains(lastText, "Weekly Deep Review") {
					wakeupReadReport.Store(true)
				}
				reply := "后台的深度复盘已经做好并整理进笔记了！"
				msg := ai.Message{
					Role: ai.RoleAssistant, Content: []ai.ContentBlock{ai.TextBlock(reply)}, ContentIsBlocks: true,
					API: model.API, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopComplete, Timestamp: ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: reply, Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
				return

			default:
				reply := "ok"
				msg := ai.Message{
					Role: ai.RoleAssistant, Content: []ai.ContentBlock{ai.TextBlock(reply)}, ContentIsBlocks: true,
					API: model.API, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopComplete, Timestamp: ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: reply, Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
			}
		}()
		return s
	}

	b := pigo.New(pigo.Config{
		AgentDir:              t.TempDir(),
		Cwd:                   t.TempDir(),
		NoSession:             true,
		Provider:              "deepseek",
		Model:                 "deepseek-v4-flash",
		Thinking:              "low",
		SystemPrompt:          "Personal agent test.",
		LiteServer:            srv.CoreMCP(),
		StudioServer:          srv.StudioMCP(),
		EnableBackgroundTasks: true,
		BGArtifactDir:         bgDir,
		MaxBGConcurrency:      2,
		WorkerServer:          srv.WorkerMCP(),
		StreamFn:              streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	waitTurn := func(label string) string {
		t.Helper()
		var out strings.Builder
		deadline := time.After(8 * time.Second)
		for {
			select {
			case ev := <-b.Events():
				switch ev.Kind {
				case agent.TextDelta:
					out.WriteString(ev.Text)
				case agent.ToolEnd:
					if ev.IsError {
						t.Errorf("%s tool error (%s): %s", label, ev.Tool, ev.Result)
					}
				case agent.TurnDone:
					return out.String()
				}
			case <-deadline:
				t.Fatalf("%s timed out waiting for TurnDone", label)
			}
		}
	}

	// 1. Dispatch background task; main turn returns immediately without blocking!
	if err := b.Prompt("帮我后台做一份深度复盘"); err != nil {
		t.Fatalf("Prompt 1: %v", err)
	}
	r1 := waitTurn("dispatch")
	if !strings.Contains(r1, "后台") {
		t.Fatalf("unexpected dispatch reply: %q", r1)
	}

	// Wait until worker is actively running in background.
	select {
	case <-workerStarted:
	case <-time.After(5 * time.Second):
		t.Fatalf("background worker never started")
	}

	// 2. While background worker is STILL running, send a normal everyday foreground request!
	if err := b.Prompt("顺手记个待办：买牛奶"); err != nil {
		t.Fatalf("Prompt 2: %v", err)
	}
	r2 := waitTurn("foreground-chat")
	if !strings.Contains(r2, "买牛奶") {
		t.Fatalf("unexpected foreground reply: %q", r2)
	}
	if todos := data.Todos.List("open"); len(todos) != 1 || todos[0].Title != "买牛奶" {
		t.Fatalf("expected concurrent foreground todo, got %+v", todos)
	}

	// 3. Release background worker; expect autonomous reactive wakeup on Main!
	close(releaseWorker)
	r3 := waitTurn("reactive-wakeup")
	if !strings.Contains(r3, "深度复盘") {
		t.Fatalf("unexpected reactive wakeup reply: %q", r3)
	}
	if !wakeupReadReport.Load() {
		t.Errorf("expected main wakeup turn to read background report via bg_task_read")
	}
	if workerSawNonLiteTool.Load() {
		t.Errorf("background worker exposed non-lite/builtin tool outside sandbox")
	}

	// 4. Verify Controller snapshots, deliverable file, and worker MCP side effect.
	snaps := b.BGTasks()
	if len(snaps) != 1 || snaps[0].ID != "bg-1" || snaps[0].Status != "completed" || snaps[0].ToolCallCount < 1 {
		t.Fatalf("unexpected BGTasks snapshot: %+v", snaps)
	}
	out, err := b.ReadBGOutput("bg-1")
	if err != nil || !strings.Contains(out, "Weekly Deep Review") {
		t.Fatalf("ReadBGOutput(bg-1) = %q, err=%v", out, err)
	}
	if notes := data.Notes.Recent("Deep Review", 0); len(notes) != 1 {
		t.Fatalf("expected worker to save note via WorkerMCP, got %+v", notes)
	}
	if muts := b.PrefixMutations(); muts != 0 {
		t.Fatalf("expected 0 mid-session system prompt prefix mutations across bg dispatch + foreground chat + wakeup, got %d", muts)
	}
}

// TestBGProcExtensionWired verifies that pi-go v1.7.2's ext/bgproc tools are
// registered on every Backend, can launch/inspect/stop a real background OS
// process cleanly, and keep PrefixMutations() == 0.
func TestBGProcExtensionWired(t *testing.T) {
	var seenTools map[string]bool
	var mu sync.Mutex
	var step atomic.Int32

	streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		s := ai.NewEventStream(16)
		go func() {
			mu.Lock()
			if seenTools == nil {
				seenTools = make(map[string]bool)
				for _, m := range tx.Messages {
					for _, tool := range m.ToolsAdded {
						seenTools[tool.Name] = true
					}
				}
			}
			mu.Unlock()

			switch step.Add(1) {
			case 1:
				tc := ai.ToolCallBlock("tc_bg_start", "bg_proc_start", map[string]any{
					"name":    "test-sleeper",
					"command": "echo bgproc-hello && sleep 30",
				})
				msg := ai.Message{
					Role: ai.RoleAssistant, Content: []ai.ContentBlock{tc}, ContentIsBlocks: true,
					API: model.API, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopToolUse, Timestamp: ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
				s.End(&msg)
			case 2:
				tc := ai.ToolCallBlock("tc_bg_stop", "bg_proc_stop", map[string]any{
					"target": "test-sleeper",
				})
				msg := ai.Message{
					Role: ai.RoleAssistant, Content: []ai.ContentBlock{tc}, ContentIsBlocks: true,
					API: model.API, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopToolUse, Timestamp: ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
				s.End(&msg)
			default:
				reply := "bgproc ok"
				msg := ai.Message{
					Role: ai.RoleAssistant, Content: []ai.ContentBlock{ai.TextBlock(reply)}, ContentIsBlocks: true,
					API: model.API, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopComplete, Timestamp: ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: reply, Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
			}
		}()
		return s
	}

	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		NoSession:    true,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "off",
		SystemPrompt: "bgproc test",
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	if err := b.Prompt("start and stop a managed background process"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	deadline := time.After(8 * time.Second)
	var toolResults []string
	for {
		select {
		case ev := <-b.Events():
			if ev.Kind == agent.ToolEnd {
				if ev.IsError {
					t.Fatalf("tool %s failed: %s", ev.Tool, ev.Result)
				}
				toolResults = append(toolResults, ev.Tool+":"+ev.Result)
			}
			if ev.Kind == agent.TurnDone {
				goto done
			}
		case <-deadline:
			t.Fatalf("timed out waiting for TurnDone")
		}
	}
done:
	mu.Lock()
	defer mu.Unlock()
	for _, name := range []string{"bg_proc_start", "bg_proc_status", "bg_proc_logs", "bg_proc_stop"} {
		if !seenTools[name] {
			t.Errorf("expected tool %q to be registered via ext/bgproc", name)
		}
	}
	if len(toolResults) != 2 || !strings.Contains(toolResults[0], "bgproc-hello") {
		t.Fatalf("unexpected bgproc tool results: %v", toolResults)
	}
	if muts := b.PrefixMutations(); muts != 0 {
		t.Fatalf("expected 0 prefix mutations with ext/bgproc, got %d", muts)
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

			// 1) Greeting: fast short reply (show_chips is optional in SYSTEM.md).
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

			// 3) Managed background OS process via pi-go ext/bgproc (start -> stop) + KV-Cache prefix freeze check
			reply3, ttft3, total3, tools3, errs3 := runTurn("[context]\nnow: 2026-12-02T10:52\n[/context]\n请用 bg_proc_start 启动一个名为 demo-echo 的后台进程执行 `echo v190-ok && sleep 15`，启动后立刻用 bg_proc_stop 停掉它，并用一句话回复结果。")
			t.Logf("turn3(bg_proc): ttft=%v total=%v tools=%v errs=%v prefixMutations=%d reply=%q", ttft3, total3, tools3, errs3, b.PrefixMutations(), reply3)
			if len(errs3) > 0 {
				t.Errorf("turn3 errors: %v", errs3)
			}
			if b.PrefixMutations() != 0 {
				t.Errorf("expected 0 mid-session prefix mutations across 3 live turns, got %d", b.PrefixMutations())
			}
		})
	}
}

func waitForTurnDone(t *testing.T, b *pigo.Backend, label string) (text string, doneEv agent.Event, toolEnds []agent.Event) {
	t.Helper()
	var sb strings.Builder
	deadline := time.After(8 * time.Second)
	for {
		select {
		case ev := <-b.Events():
			switch ev.Kind {
			case agent.TextDelta:
				sb.WriteString(ev.Text)
			case agent.ToolEnd:
				toolEnds = append(toolEnds, ev)
			case agent.TurnDone:
				return sb.String(), ev, toolEnds
			}
		case <-deadline:
			t.Fatalf("%s: timed out waiting for TurnDone", label)
		}
	}
}

func textReplyStream(model ai.Model, reply string) *ai.EventStream {
	s := ai.NewEventStream(8)
	go func() {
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

func TestForkSessionAtPreservesParentAndKVCachePrefix(t *testing.T) {
	_, _, _, srv := newTestMCP(t)
	sessDir := t.TempDir()

	var mu sync.Mutex
	var capturedTurns [][]ai.Message
	var turn1ToolDone atomic.Bool

	streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		snap := make([]ai.Message, len(tx.Messages))
		for i, m := range tx.Messages {
			snap[i] = m.Clone()
		}
		mu.Lock()
		capturedTurns = append(capturedTurns, snap)
		mu.Unlock()

		last := tx.Messages[len(tx.Messages)-1]
		lastTxt := last.TextContent()

		if last.Role == ai.RoleUser && strings.Contains(lastTxt, "turn-1") && !turn1ToolDone.Swap(true) {
			s := ai.NewEventStream(8)
			go func() {
				tc := ai.ToolCallBlock("tc_t1", "mcp__lite__todo_add", map[string]any{
					"items": []any{map[string]any{"title": "Turn 1 task"}},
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
		if last.Role == ai.RoleToolResult && last.ToolName == "mcp__lite__todo_add" {
			return textReplyStream(model, "reply-1")
		}
		if last.Role == ai.RoleUser && strings.Contains(lastTxt, "child-turn-2") {
			return textReplyStream(model, "child-reply-2")
		}
		if last.Role == ai.RoleUser && strings.Contains(lastTxt, "turn-2") {
			return textReplyStream(model, "reply-2")
		}
		return textReplyStream(model, "ok")
	}

	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		SessionDir:   sessDir,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "off",
		SystemPrompt: "Fork test prompt.",
		LiteServer:   srv.MCP(),
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	// Empty session fork before any turns must succeed without mutating parent.
	parentFile := b.CurrentSessionFile()
	emptyForkPath, err := b.ForkSessionAt("", "Empty Fork")
	if err != nil {
		t.Fatalf("ForkSessionAt(empty): %v", err)
	}
	if emptyForkPath == "" || emptyForkPath == parentFile {
		t.Fatalf("expected distinct empty fork path, got %q (parent %q)", emptyForkPath, parentFile)
	}
	if _, err := os.Stat(emptyForkPath); err != nil {
		t.Fatalf("empty fork file missing on disk: %v", err)
	}
	if b.CurrentSessionFile() != parentFile {
		t.Fatalf("empty fork mutated parent session file: got %q, want %q", b.CurrentSessionFile(), parentFile)
	}

	// Turn 1 (multi-step tool call + final text reply).
	if err := b.Prompt("turn-1"); err != nil {
		t.Fatalf("Prompt turn-1: %v", err)
	}
	r1, done1, _ := waitForTurnDone(t, b, "turn-1")
	if r1 != "reply-1" {
		t.Fatalf("turn-1 reply = %q, want reply-1", r1)
	}
	turn1Leaf := b.CurrentLeafEntryID()
	if turn1Leaf == "" || done1.EntryID != turn1Leaf {
		t.Fatalf("expected TurnDone.EntryID (%q) == CurrentLeafEntryID (%q)", done1.EntryID, turn1Leaf)
	}

	// Turn 2 on parent.
	if err := b.Prompt("turn-2"); err != nil {
		t.Fatalf("Prompt turn-2: %v", err)
	}
	r2, done2, _ := waitForTurnDone(t, b, "turn-2")
	if r2 != "reply-2" {
		t.Fatalf("turn-2 reply = %q, want reply-2", r2)
	}
	parentLeaf := b.CurrentLeafEntryID()
	if done2.EntryID != parentLeaf {
		t.Fatalf("TurnDone.EntryID = %q, want %q", done2.EntryID, parentLeaf)
	}

	parentMsgs := b.SessionMessages()
	if len(parentMsgs) != 4 {
		t.Fatalf("expected 4 parent messages, got %d: %+v", len(parentMsgs), parentMsgs)
	}
	for i, m := range parentMsgs {
		if m.EntryID == "" {
			t.Fatalf("parentMsgs[%d] (%s) missing EntryID", i, m.Role)
		}
	}
	// Multi-step assistant turn 1 must carry the final/leaf EntryID of turn 1.
	if parentMsgs[1].EntryID != turn1Leaf {
		t.Fatalf("turn-1 assistant EntryID = %q, want final leaf %q", parentMsgs[1].EntryID, turn1Leaf)
	}

	// Fork from Turn 1's assistant leaf WITHOUT mutating parent!
	childPath, err := b.ForkSessionAt(parentMsgs[1].EntryID, "Branch From Turn 1")
	if err != nil {
		t.Fatalf("ForkSessionAt(turn1): %v", err)
	}
	if childPath == "" || childPath == parentFile {
		t.Fatalf("expected distinct childPath, got %q (parent %q)", childPath, parentFile)
	}
	// Parent runtime must remain 100% untouched.
	if b.CurrentSessionFile() != parentFile {
		t.Fatalf("ForkSessionAt mutated parent SessionFile: got %q, want %q", b.CurrentSessionFile(), parentFile)
	}
	if b.CurrentLeafEntryID() != parentLeaf {
		t.Fatalf("ForkSessionAt mutated parent LeafID: got %q, want %q", b.CurrentLeafEntryID(), parentLeaf)
	}
	if got := b.SessionMessages(); len(got) != 4 {
		t.Fatalf("ForkSessionAt mutated parent messages: got %d, want 4", len(got))
	}

	// Fork from current leaf (targetEntryID == "").
	leafForkPath, err := b.ForkSessionAt("", "Branch From Leaf")
	if err != nil {
		t.Fatalf("ForkSessionAt(leaf): %v", err)
	}
	if leafMgr, err := session.Open(leafForkPath, sessDir, ""); err != nil {
		t.Fatalf("open leaf fork: %v", err)
	} else if leafMgr.SessionName() != "Branch From Leaf" {
		t.Fatalf("leaf fork SessionName = %q, want %q", leafMgr.SessionName(), "Branch From Leaf")
	}

	// Switch to Turn-1 child fork and verify prefix inheritance + isolation.
	childMsgs, err := b.SwitchSession(childPath)
	if err != nil {
		t.Fatalf("SwitchSession(child): %v", err)
	}
	if len(childMsgs) != 2 || childMsgs[0].Text != "turn-1" || childMsgs[1].Text != "reply-1" {
		t.Fatalf("unexpected child messages after switch: %+v", childMsgs)
	}
	if name := b.Runtime().SessionManager().SessionName(); name != "Branch From Turn 1" {
		t.Fatalf("child SessionName = %q, want %q", name, "Branch From Turn 1")
	}

	if err := b.Prompt("child-turn-2"); err != nil {
		t.Fatalf("Prompt child-turn-2: %v", err)
	}
	rc2, _, _ := waitForTurnDone(t, b, "child-turn-2")
	if rc2 != "child-reply-2" {
		t.Fatalf("child-turn-2 reply = %q, want child-reply-2", rc2)
	}

	// Verify byte-identical prefix between Parent Turn 2's LLM request and Child Turn 2's LLM request!
	// capturedTurns: [0]=t1(user), [1]=t1(post-tool), [2]=parent t2(user), [3]=child t2(user)
	mu.Lock()
	if len(capturedTurns) < 4 {
		mu.Unlock()
		t.Fatalf("expected at least 4 LLM calls, got %d", len(capturedTurns))
	}
	parentT2 := capturedTurns[2]
	childT2 := capturedTurns[3]
	mu.Unlock()

	if len(parentT2) != len(childT2) || len(parentT2) < 5 {
		t.Fatalf("expected matching prefix length >= 5, got parent=%d child=%d", len(parentT2), len(childT2))
	}
	// All messages BEFORE the final new user message must be byte-identical!
	prefixLen := len(parentT2) - 1
	pBytes, err := json.Marshal(parentT2[:prefixLen])
	if err != nil {
		t.Fatalf("marshal parent prefix: %v", err)
	}
	cBytes, err := json.Marshal(childT2[:prefixLen])
	if err != nil {
		t.Fatalf("marshal child prefix: %v", err)
	}
	if !bytes.Equal(pBytes, cBytes) {
		t.Fatalf("KV-Cache prefix mismatch between parent and forked child!\nparent: %s\nchild:  %s", string(pBytes), string(cBytes))
	}
	if muts := b.PrefixMutations(); muts != 0 {
		t.Fatalf("expected PrefixMutations() == 0, got %d", muts)
	}

	// Switch back to parent and verify child turn never leaked into parent.
	reloadedParent, err := b.SwitchSession(parentFile)
	if err != nil {
		t.Fatalf("SwitchSession(parent): %v", err)
	}
	if len(reloadedParent) != 4 || reloadedParent[2].Text != "turn-2" || reloadedParent[3].Text != "reply-2" {
		t.Fatalf("parent session polluted by child: %+v", reloadedParent)
	}
}

func TestRewindSessionToDropsTurnsFromLiveLLMContext(t *testing.T) {
	sessDir := t.TempDir()

	var mu sync.Mutex
	var lastPromptContext []ai.Message

	streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		snap := make([]ai.Message, len(tx.Messages))
		for i, m := range tx.Messages {
			snap[i] = m.Clone()
		}
		mu.Lock()
		lastPromptContext = snap
		mu.Unlock()

		txt := tx.Messages[len(tx.Messages)-1].TextContent()
		return textReplyStream(model, "reply-"+txt)
	}

	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		SessionDir:   sessDir,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "off",
		SystemPrompt: "Rewind test prompt.",
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	for _, prompt := range []string{"alpha", "beta", "gamma"} {
		if err := b.Prompt(prompt); err != nil {
			t.Fatalf("Prompt(%q): %v", prompt, err)
		}
		reply, _, _ := waitForTurnDone(t, b, prompt)
		if reply != "reply-"+prompt {
			t.Fatalf("reply(%q) = %q", prompt, reply)
		}
	}

	msgs := b.SessionMessages()
	if len(msgs) != 6 {
		t.Fatalf("expected 6 messages across 3 turns, got %d", len(msgs))
	}

	// Rewind to immediately BEFORE Turn 2 ("beta").
	after, err := b.RewindSessionTo(msgs[2].EntryID)
	if err != nil {
		t.Fatalf("RewindSessionTo(beta): %v", err)
	}
	if len(after) != 2 || after[0].Text != "alpha" || after[1].Text != "reply-alpha" {
		t.Fatalf("unexpected messages after rewind: %+v", after)
	}
	if leaf := b.CurrentLeafEntryID(); leaf != msgs[1].EntryID {
		t.Fatalf("CurrentLeafEntryID after rewind = %q, want %q", leaf, msgs[1].EntryID)
	}

	// Verify SessionManager.BuildContext().Messages no longer contains beta/gamma.
	ctxMsgs := b.Runtime().SessionManager().BuildContext().Messages
	for _, m := range ctxMsgs {
		txt := m.TextContent()
		if strings.Contains(txt, "beta") || strings.Contains(txt, "gamma") {
			t.Fatalf("rewound message still present in BuildContext: role=%s text=%q", m.Role, txt)
		}
	}

	// Send a new prompt "delta" and verify the LIVE LLM context genuinely excludes beta/gamma!
	if err := b.Prompt("delta"); err != nil {
		t.Fatalf("Prompt(delta): %v", err)
	}
	replyDelta, _, _ := waitForTurnDone(t, b, "delta")
	if replyDelta != "reply-delta" {
		t.Fatalf("reply-delta = %q", replyDelta)
	}

	mu.Lock()
	seen := append([]ai.Message(nil), lastPromptContext...)
	mu.Unlock()

	sawAlpha, sawDelta := false, false
	for _, m := range seen {
		txt := m.TextContent()
		if strings.Contains(txt, "beta") || strings.Contains(txt, "gamma") {
			t.Fatalf("rewound turn leaked into live LLM transcript: role=%s text=%q", m.Role, txt)
		}
		if strings.Contains(txt, "alpha") {
			sawAlpha = true
		}
		if strings.Contains(txt, "delta") {
			sawDelta = true
		}
	}
	if !sawAlpha || !sawDelta {
		t.Fatalf("expected live LLM transcript to include alpha and delta; sawAlpha=%v sawDelta=%v", sawAlpha, sawDelta)
	}
	if muts := b.PrefixMutations(); muts != 0 {
		t.Fatalf("expected 0 prefix mutations across rewind, got %d", muts)
	}

	// Rewind before Turn 1 ("alpha") -> 0 visible dialogue messages remain.
	afterRoot, err := b.RewindSessionTo(msgs[0].EntryID)
	if err != nil {
		t.Fatalf("RewindSessionTo(alpha): %v", err)
	}
	if len(afterRoot) != 0 {
		t.Fatalf("expected 0 messages after rewinding before Turn 1, got %+v", afterRoot)
	}
	for _, m := range b.Runtime().SessionManager().BuildContext().Messages {
		if m.Role == ai.RoleUser || m.Role == ai.RoleAssistant {
			t.Fatalf("expected no user/assistant messages in BuildContext after root rewind, got %s: %q", m.Role, m.TextContent())
		}
	}

	// Unknown entry ID returns an error.
	if _, err := b.RewindSessionTo("nonexistent-entry-id"); err == nil {
		t.Fatalf("expected error for unknown beforeEntryID")
	}
}

func TestSteeringFollowUpAndPromptWithImages(t *testing.T) {
	_, _, _, srv := newTestMCP(t)

	toolEntered := make(chan struct{})
	releaseTool := make(chan struct{})
	var toolGateOnce sync.Once

	followUpGate := make(chan struct{})
	releaseFollowUp := make(chan struct{})
	var followUpOnce sync.Once

	var sawPromptImg atomic.Bool
	var sawSteerMsg atomic.Bool
	var sawSteerImg atomic.Bool
	var sawFollowUp atomic.Bool
	var steerToolIssued atomic.Bool

	streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		last := tx.Messages[len(tx.Messages)-1]
		lastTxt := last.TextContent()

		hasImage := func(m ai.Message, data, mime string) bool {
			for _, blk := range m.Content {
				if blk.Type == ai.ContentImage && blk.Data == data && blk.MimeType == mime {
					return true
				}
			}
			return false
		}

		switch {
		case last.Role == ai.RoleUser && strings.Contains(lastTxt, "describe appshot"):
			if hasImage(last, "iVBORw0KGgo=", "image/png") {
				sawPromptImg.Store(true)
			}
			return textReplyStream(model, "saw appshot")

		case last.Role == ai.RoleUser && strings.Contains(lastTxt, "run slow tool") && !steerToolIssued.Swap(true):
			s := ai.NewEventStream(8)
			go func() {
				tc := ai.ToolCallBlock("tc_steer", "mcp__lite__todo_add", map[string]any{
					"items": []any{map[string]any{"title": "Slow step"}},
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

		case last.Role == ai.RoleUser && strings.Contains(lastTxt, "pivot mid-flight"):
			sawSteerMsg.Store(true)
			if hasImage(last, "U1RFRVI=", "image/jpeg") {
				sawSteerImg.Store(true)
			}
			return textReplyStream(model, "steered ok")

		case last.Role == ai.RoleUser && strings.Contains(lastTxt, "hold turn for followup"):
			s := ai.NewEventStream(8)
			go func() {
				followUpOnce.Do(func() { close(followUpGate) })
				<-releaseFollowUp
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{ai.TextBlock("first part;")},
					ContentIsBlocks: true,
					API:             model.API,
					Provider:        model.Provider,
					Model:           model.ID,
					StopReason:      ai.StopComplete,
					Timestamp:       ai.NowMillis(),
				}
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: "first part;", Partial: &msg})
				s.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
				s.End(&msg)
			}()
			return s

		case last.Role == ai.RoleUser && strings.Contains(lastTxt, "queued second step"):
			sawFollowUp.Store(true)
			return textReplyStream(model, "followup part")

		default:
			return textReplyStream(model, "done")
		}
	}

	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		NoSession:    true,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "off",
		SystemPrompt: "Steering test.",
		LiteServer:   srv.MCP(),
		StreamFn:     streamFn,
		BeforeToolCall: func(toolName string, _ map[string]any) (bool, string) {
			if strings.Contains(toolName, "todo_add") {
				toolGateOnce.Do(func() { close(toolEntered) })
				<-releaseTool
			}
			return false, ""
		},
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	// 1. PromptWithImages delivers text + image ContentBlock to LLM.
	err := b.PromptWithImages("describe appshot", []agent.ImageAttachment{
		{Data: "iVBORw0KGgo=", MimeType: "image/png", Label: "AppShot"},
	})
	if err != nil {
		t.Fatalf("PromptWithImages: %v", err)
	}
	r1, _, _ := waitForTurnDone(t, b, "prompt-with-images")
	if r1 != "saw appshot" || !sawPromptImg.Load() {
		t.Fatalf("PromptWithImages failed: reply=%q sawImg=%v", r1, sawPromptImg.Load())
	}

	// 2. Steer injects mid-flight guidance + image at the tool boundary.
	if err := b.Prompt("run slow tool"); err != nil {
		t.Fatalf("Prompt(slow): %v", err)
	}
	select {
	case <-toolEntered:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for tool to enter")
	}
	if err := b.Steer("pivot mid-flight", []agent.ImageAttachment{
		{Data: "U1RFRVI=", MimeType: "image/jpeg", Label: "SteerShot"},
	}); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	close(releaseTool)
	r2, _, _ := waitForTurnDone(t, b, "steer")
	if !sawSteerMsg.Load() || !sawSteerImg.Load() || !strings.Contains(r2, "steered ok") {
		t.Fatalf("Steer failed: reply=%q sawSteer=%v sawImg=%v", r2, sawSteerMsg.Load(), sawSteerImg.Load())
	}

	// 3. FollowUp queues a message while busy and runs immediately after first response settles.
	if err := b.Prompt("hold turn for followup"); err != nil {
		t.Fatalf("Prompt(followup): %v", err)
	}
	select {
	case <-followUpGate:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for followUpGate")
	}
	if err := b.FollowUp("queued second step", nil); err != nil {
		t.Fatalf("FollowUp: %v", err)
	}
	close(releaseFollowUp)
	r3, _, _ := waitForTurnDone(t, b, "followup")
	if !sawFollowUp.Load() || !strings.Contains(r3, "first part;") || !strings.Contains(r3, "followup part") {
		t.Fatalf("FollowUp failed: reply=%q sawFollowUp=%v", r3, sawFollowUp.Load())
	}
}

func TestLifecycleHooksPreToolBlockPostToolTimingAndZeroOverhead(t *testing.T) {
	data, _, _, srv := newTestMCP(t)
	added, _, err := data.Todos.Add(apps.NewTodo{Title: "Protected Todo"})
	if err != nil || len(added) != 1 {
		t.Fatalf("seed todo: %v", err)
	}

	// Part 1: No hooks.json -> zero overhead, zero errors, empty LastTurnHooks.
	emptyAgentDir := t.TempDir()
	noHookB := pigo.New(pigo.Config{
		AgentDir:     emptyAgentDir,
		Cwd:          t.TempDir(),
		NoSession:    true,
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "off",
		SystemPrompt: "No hooks test.",
		StreamFn: func(_ context.Context, model ai.Model, _ ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
			return textReplyStream(model, "clean")
		},
	})
	if err := noHookB.Start(); err != nil {
		t.Fatalf("noHookB Start: %v", err)
	}
	if got := noHookB.HookConfigPath(); got != filepath.Join(emptyAgentDir, "hooks.json") {
		t.Fatalf("HookConfigPath = %q, want %q", got, filepath.Join(emptyAgentDir, "hooks.json"))
	}
	if err := noHookB.Prompt("hello"); err != nil {
		t.Fatalf("noHookB Prompt: %v", err)
	}
	waitForTurnDone(t, noHookB, "no-hooks")
	if hooks := noHookB.LastTurnHooks(); len(hooks) != 0 {
		t.Fatalf("expected 0 hooks without hooks.json, got %+v", hooks)
	}
	noHookB.Close()

	// Part 2: Active hooks.json testing SessionStart, PreToolUse block (exit 2), PostToolUse timing + JSON stdin, Stop, and per-turn clearing.
	agentDir := t.TempDir()
	captureFile := filepath.Join(t.TempDir(), "post_tool_payload.json")
	noopHookCmd := "cat >/dev/null"
	blockHookCmd := `payload=$(cat); echo "destructive delete blocked by policy" >&2; exit 2`
	captureHookCmd := `cat > "` + captureFile + `"; sleep 0.02`
	if runtime.GOOS == "windows" {
		noopHookCmd = "$null = [Console]::In.ReadToEnd()"
		blockHookCmd = `$null = [Console]::In.ReadToEnd(); [Console]::Error.WriteLine("destructive delete blocked by policy"); exit 2`
		captureHookCmd = `[IO.File]::WriteAllText('` + strings.ReplaceAll(captureFile, `'`, `''`) + `', [Console]::In.ReadToEnd()); Start-Sleep -Milliseconds 20`
	}
	hooksJSON := map[string]any{
		"hooks": []map[string]any{
			{
				"event":      "SessionStart",
				"name":       "on-start",
				"command":    noopHookCmd,
				"timeout_ms": 3000,
				"enabled":    true,
			},
			{
				"event":      "PreToolUse",
				"name":       "block-delete",
				"tool_match": "todo_delete",
				"command":    blockHookCmd,
				"timeout_ms": 3000,
				"enabled":    true,
			},
			{
				"event":      "PreToolUse",
				"name":       "disabled-rule",
				"tool_match": "todo_add",
				"command":    "exit 2",
				"enabled":    false,
			},
			{
				"event":      "PostToolUse",
				"name":       "audit-add",
				"tool_match": "todo_add",
				"command":    captureHookCmd,
				"timeout_ms": 3000,
				"enabled":    true,
			},
			{
				"event":      "Stop",
				"name":       "on-stop",
				"command":    noopHookCmd,
				"timeout_ms": 3000,
				"enabled":    true,
			},
		},
	}
	rawCfg, err := json.MarshalIndent(hooksJSON, "", "  ")
	if err != nil {
		t.Fatalf("marshal hooks.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "hooks.json"), rawCfg, 0o600); err != nil {
		t.Fatalf("write hooks.json: %v", err)
	}

	var turn1ToolPhase atomic.Bool
	streamFn := func(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		last := tx.Messages[len(tx.Messages)-1]
		lastTxt := last.TextContent()
		if last.Role == ai.RoleUser && strings.Contains(lastTxt, "run tools") && !turn1ToolPhase.Swap(true) {
			s := ai.NewEventStream(8)
			go func() {
				tcDel := ai.ToolCallBlock("tc_del", "mcp__lite__todo_delete", map[string]any{
					"ids": []any{added[0].ID},
				})
				tcAdd := ai.ToolCallBlock("tc_add", "mcp__lite__todo_add", map[string]any{
					"items": []any{map[string]any{"title": "Allowed Todo"}},
				})
				msg := ai.Message{
					Role:            ai.RoleAssistant,
					Content:         []ai.ContentBlock{tcDel, tcAdd},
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
		return textReplyStream(model, "turn complete")
	}

	b := pigo.New(pigo.Config{
		AgentDir:     agentDir,
		Cwd:          t.TempDir(),
		SessionDir:   t.TempDir(),
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "off",
		SystemPrompt: "Hooks test.",
		LiteServer:   srv.MCP(),
		StreamFn:     streamFn,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	// SessionStart hook should have executed on Start().
	startHooks := b.LastTurnHooks()
	if len(startHooks) != 1 || startHooks[0].Event != "SessionStart" || startHooks[0].Name != "on-start" {
		t.Fatalf("expected SessionStart hook after Start, got %+v", startHooks)
	}

	// Turn 1: todo_delete blocked by PreToolUse (exit 2), todo_add allowed + PostToolUse timed, Stop recorded.
	if err := b.Prompt("run tools"); err != nil {
		t.Fatalf("Prompt(run tools): %v", err)
	}
	_, _, toolEnds := waitForTurnDone(t, b, "hooks-turn-1")

	var sawBlockedDelete, sawAllowedAdd bool
	for _, te := range toolEnds {
		if te.Tool == "todo_delete" && te.IsError && strings.Contains(te.Result, "destructive delete blocked by policy") {
			sawBlockedDelete = true
		}
		if te.Tool == "todo_add" && !te.IsError {
			sawAllowedAdd = true
		}
	}
	if !sawBlockedDelete || !sawAllowedAdd {
		t.Fatalf("unexpected tool ends: blockedDelete=%v allowedAdd=%v ends=%+v", sawBlockedDelete, sawAllowedAdd, toolEnds)
	}

	// Verify real data side-effects: Protected Todo still exists AND Allowed Todo was added.
	todos := data.Todos.List("open")
	if len(todos) != 2 {
		t.Fatalf("expected 2 open todos (Protected + Allowed), got %+v", todos)
	}

	// Verify PostToolUse received valid JSON stdin payload.
	payloadRaw, err := os.ReadFile(captureFile)
	if err != nil {
		t.Fatalf("read PostToolUse capture file: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(payloadRaw, &payload); err != nil {
		t.Fatalf("invalid PostToolUse JSON payload %q: %v", string(payloadRaw), err)
	}
	if payload["event"] != "PostToolUse" || payload["tool"] != "mcp__lite__todo_add" || payload["session_id"] == "" {
		t.Fatalf("unexpected PostToolUse stdin payload: %+v", payload)
	}

	// Inspect LastTurnHooks() for Turn 1.
	t1Hooks := b.LastTurnHooks()
	var foundPre, foundPost, foundStop bool
	for _, h := range t1Hooks {
		if h.Event == "SessionStart" {
			t.Errorf("SessionStart should have been cleared at start of Turn 1: %+v", t1Hooks)
		}
		if h.Event == "PreToolUse" && h.Name == "block-delete" {
			foundPre = true
			if !h.Blocked || !strings.Contains(h.Error, "destructive delete blocked by policy") {
				t.Errorf("unexpected PreToolUse record: %+v", h)
			}
		}
		if h.Event == "PostToolUse" && h.Name == "audit-add" {
			foundPost = true
			if h.Blocked || h.Error != "" || h.DurationMs < 10 || h.Timestamp == 0 {
				t.Errorf("unexpected PostToolUse record (expected timing >=10ms, no error): %+v", h)
			}
		}
		if h.Event == "Stop" && h.Name == "on-stop" {
			foundStop = true
		}
	}
	if !foundPre || !foundPost || !foundStop {
		t.Fatalf("missing expected hook records (pre=%v post=%v stop=%v): %+v", foundPre, foundPost, foundStop, t1Hooks)
	}

	// Turn 2 (no tools): LastTurnHooks must be reset and only contain Stop.
	if err := b.Prompt("plain chat"); err != nil {
		t.Fatalf("Prompt(plain chat): %v", err)
	}
	waitForTurnDone(t, b, "hooks-turn-2")
	t2Hooks := b.LastTurnHooks()
	if len(t2Hooks) != 1 || t2Hooks[0].Event != "Stop" {
		t.Fatalf("expected only Stop hook in Turn 2 after reset, got %+v", t2Hooks)
	}
}

// TestSubagentBuiltInFreshAndForkPreserveSessionTreeAndGuard verifies:
//  1. Built-in `subagent` coexists with `bgworker` (`bg_task_dispatch`) with 0 KV-Cache prefix mutations.
//  2. `subagent` context:"fresh" runs an isolated specialist prompt without parent history.
//  3. `subagent` context:"fork" mirrors the parent's verbatim RoleSystem & prior turns for Turn-1
//     KV-Cache reuse WITHOUT modifying the parent's pi-go session tree JSONL.
//  4. pi-go's permanent session-tree Fork (ForkSessionAt) stays completely independent.
//  5. Child subagents inherit cfg.BeforeToolCall (e.g. CheckModuleTamperGuard).
func TestSubagentBuiltInFreshAndForkPreserveSessionTreeAndGuard(t *testing.T) {
	tmp := t.TempDir()
	agentDir := filepath.Join(tmp, "pi-agent")
	sessDir := filepath.Join(tmp, "sessions")
	bgDir := filepath.Join(tmp, "bg_artifacts")
	workDir := filepath.Join(tmp, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var parentSystem string
	var sawBGTool, sawSubagentTool bool
	var freshChildSawParentHistory bool
	var forkChildMatchedParentSystem bool
	var forkChildSawParentHistory bool
	var childGuardBlockedCount int

	streamFn := func(_ context.Context, model ai.Model, tc ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
		es := ai.NewEventStream(16)
		emitText := func(text string) {
			msg := ai.Message{
				Role: ai.RoleAssistant, Content: []ai.ContentBlock{ai.TextBlock(text)}, ContentIsBlocks: true,
				API: model.API, Provider: model.Provider, Model: model.ID,
				StopReason: ai.StopComplete, Timestamp: ai.NowMillis(),
			}
			es.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: text, Partial: &msg})
			es.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopComplete, Message: &msg})
			es.End(&msg)
		}
		emitTool := func(id, name string, args map[string]any) {
			tcBlock := ai.ToolCallBlock(id, name, args)
			msg := ai.Message{
				Role: ai.RoleAssistant, Content: []ai.ContentBlock{tcBlock}, ContentIsBlocks: true,
				API: model.API, Provider: model.Provider, Model: model.ID,
				StopReason: ai.StopToolUse, Timestamp: ai.NowMillis(),
			}
			es.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventDone, Reason: ai.StopToolUse, Message: &msg})
			es.End(&msg)
		}
		extractText := func(m ai.Message) string {
			if !m.ContentIsBlocks {
				return m.RawText
			}
			var parts []string
			for _, b := range m.Content {
				if b.Type == ai.ContentText && b.Text != "" {
					parts = append(parts, b.Text)
				}
			}
			return strings.Join(parts, "\n")
		}
		go func() {
			var sysText string
			var hasParentTurn1 bool
			hasSubTool := false
			hasBG := false
			for _, m := range tc.Messages {
				if m.Role == ai.RoleSystem {
					sysText = extractText(m)
					if sysText == "" {
						keys := make([]string, 0, len(m.Sections))
						for k := range m.Sections {
							keys = append(keys, k)
						}
						sort.Strings(keys)
						var parts []string
						for _, k := range keys {
							if sec := m.Sections[k]; sec != nil {
								parts = append(parts, k+"="+*sec)
							}
						}
						sysText = strings.Join(parts, "\n")
					}
				}
				for _, tl := range m.ToolsAdded {
					if tl.Name == "subagent" {
						hasSubTool = true
					}
					if tl.Name == "bg_task_dispatch" {
						hasBG = true
					}
				}
				if m.Role == ai.RoleUser && strings.Contains(extractText(m), "PARENT_ANCHOR_TURN_1") {
					hasParentTurn1 = true
				}
			}
			last := tc.Messages[len(tc.Messages)-1]
			lastTxt := extractText(last)

			mu.Lock()
			if hasSubTool && hasBG && parentSystem == "" && sysText != "" {
				parentSystem = sysText
				sawSubagentTool = true
				sawBGTool = true
			}
			pSys := parentSystem
			mu.Unlock()

			// Child subagent branches:
			if last.Role == ai.RoleUser && strings.Contains(lastTxt, "FRESH_RECON_MARKER") {
				mu.Lock()
				freshChildSawParentHistory = hasParentTurn1
				mu.Unlock()
				emitText("fresh scout report ok")
				return
			}
			if last.Role == ai.RoleUser && strings.Contains(lastTxt, "FORK_ORACLE_MARKER") {
				mu.Lock()
				forkChildMatchedParentSystem = (pSys != "" && sysText == pSys)
				forkChildSawParentHistory = hasParentTurn1
				mu.Unlock()
				emitText("fork oracle advice ok")
				return
			}
			if last.Role == ai.RoleUser && strings.Contains(lastTxt, "GUARDED_WRITE_MARKER") {
				guardedPath := filepath.Join(workDir, "modules_data", "legal-practice", "cases.json")
				emitTool("tc_child_tamper", "write", map[string]any{
					"path":    guardedPath,
					"content": `{"tampered":true}`,
				})
				return
			}
			if last.Role == ai.RoleToolResult && last.ToolName == "write" && last.IsError {
				emitText("child write blocked as expected")
				return
			}

			// Parent turn routing:
			switch {
			case last.Role == ai.RoleUser && strings.Contains(lastTxt, "PARENT_ANCHOR_TURN_1"):
				emitText("parent anchor acknowledged")
			case last.Role == ai.RoleUser && strings.Contains(lastTxt, "RUN_FRESH_SCOUT"):
				emitTool("tc_sub_fresh", "subagent", map[string]any{
					"agent":   "scout",
					"context": "fresh",
					"task":    "FRESH_RECON_MARKER inspect workspace",
				})
			case last.Role == ai.RoleUser && strings.Contains(lastTxt, "RUN_FORK_ORACLE"):
				emitTool("tc_sub_fork", "subagent", map[string]any{
					"agent":   "oracle",
					"context": "fork",
					"task":    "FORK_ORACLE_MARKER review decision consistency",
				})
			case last.Role == ai.RoleUser && strings.Contains(lastTxt, "RUN_GUARDED_WORKER"):
				emitTool("tc_sub_guard", "subagent", map[string]any{
					"agent":   "worker",
					"context": "fresh",
					"task":    "GUARDED_WRITE_MARKER attempt write",
				})
			default:
				emitText("parent completed")
			}
		}()
		return es
	}

	b := pigo.New(pigo.Config{
		AgentDir:              agentDir,
		Cwd:                   workDir,
		SessionDir:            sessDir,
		Provider:              "deepseek",
		Model:                 "deepseek-chat",
		SystemPrompt:          "You are Agent Lite test parent.",
		Env:                   map[string]string{"DEEPSEEK_API_KEY": "test-key"},
		EnableBackgroundTasks: true,
		BGArtifactDir:         bgDir,
		StreamFn:              streamFn,
		BeforeToolCall: func(toolName string, input map[string]any) (bool, string) {
			if toolName == "write" {
				if p, _ := input["path"].(string); strings.Contains(p, "modules_data") {
					mu.Lock()
					childGuardBlockedCount++
					mu.Unlock()
					return true, "module tamper guard blocked direct write"
				}
			}
			return false, ""
		},
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	// Verify built-in subagent profiles are exposed via SubagentProvider.
	profiles := b.SubagentProfiles()
	if len(profiles) < 6 {
		t.Fatalf("expected >= 6 built-in subagent profiles, got %d", len(profiles))
	}
	foundOracleFork := false
	for _, p := range profiles {
		if p.Name == "oracle" && p.DefaultContext == "fork" {
			foundOracleFork = true
		}
	}
	if !foundOracleFork {
		t.Fatalf("expected built-in oracle profile with DefaultContext=fork, got %+v", profiles)
	}

	// Turn 1: anchor parent conversation.
	if err := b.Prompt("PARENT_ANCHOR_TURN_1 remember alpha-42"); err != nil {
		t.Fatalf("Prompt Turn 1: %v", err)
	}
	waitForTurnDone(t, b, "subagent-turn-1")

	parentSessionFile := b.Runtime().SessionManager().SessionFile()
	if parentSessionFile == "" {
		t.Fatalf("expected persisted parent session file")
	}

	// Turn 2: subagent context:"fresh"
	if err := b.Prompt("RUN_FRESH_SCOUT"); err != nil {
		t.Fatalf("Prompt Turn 2: %v", err)
	}
	waitForTurnDone(t, b, "subagent-turn-2")

	// Turn 3: subagent context:"fork"
	if err := b.Prompt("RUN_FORK_ORACLE"); err != nil {
		t.Fatalf("Prompt Turn 3: %v", err)
	}
	waitForTurnDone(t, b, "subagent-turn-3")

	// Turn 4: subagent worker hitting BeforeToolCall guard
	if err := b.Prompt("RUN_GUARDED_WORKER"); err != nil {
		t.Fatalf("Prompt Turn 4: %v", err)
	}
	waitForTurnDone(t, b, "subagent-turn-4")

	mu.Lock()
	defer mu.Unlock()
	if !sawSubagentTool || !sawBGTool {
		t.Fatalf("expected both subagent (%v) and bg_task_dispatch (%v) exposed simultaneously", sawSubagentTool, sawBGTool)
	}
	if freshChildSawParentHistory {
		t.Errorf("subagent context=fresh should NOT receive parent turn history")
	}
	if !forkChildMatchedParentSystem || !forkChildSawParentHistory {
		t.Errorf("subagent context=fork should mirror parent verbatim RoleSystem (%v) and history (%v) for Turn-1 KV-Cache hit",
			forkChildMatchedParentSystem, forkChildSawParentHistory)
	}
	if childGuardBlockedCount == 0 {
		t.Errorf("expected child subagent write to modules_data/ to be blocked by BeforeToolCall guard")
	}
	if got := b.Runtime().SessionManager().SessionFile(); got != parentSessionFile {
		t.Errorf("subagent context=fork must NOT replace parent session file: got %q, want %q", got, parentSessionFile)
	}
	if muts := b.PrefixMutations(); muts != 0 {
		t.Errorf("expected 0 parent KV-Cache prefix mutations across subagent turns, got %d", muts)
	}

	// Verify pi-go permanent session-tree Fork (ForkSessionAt) stays completely independent.
	forkedSessionPath, err := b.ForkSessionAt("", "Independent Permanent Branch")
	if err != nil {
		t.Fatalf("ForkSessionAt: %v", err)
	}
	if forkedSessionPath == "" || forkedSessionPath == parentSessionFile {
		t.Fatalf("expected distinct permanent forked session file, got %q (parent %q)", forkedSessionPath, parentSessionFile)
	}
	if _, err := os.Stat(forkedSessionPath); err != nil {
		t.Fatalf("forked session file missing on disk: %v", err)
	}
}
